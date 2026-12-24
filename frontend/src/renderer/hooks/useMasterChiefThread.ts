import { useCallback, useEffect, useRef, useState } from "react";
import type { components } from "../../api/schema";
import { apiClient, apiErrorCode } from "../lib/api-client";
import { apiErrorException } from "../lib/api-error-exception";
import { type OutboxEntry, type OutboxFailure, useMasterChiefOutbox } from "../stores/masterchief-outbox-store";

export type MasterChiefMessage = components["schemas"]["MasterChiefMessage"];
type MessagesPage = components["schemas"]["MasterChiefMessagesResponse"];

const PAGE_LIMIT = 50;
const REFRESH_MS = 5_000;
const NO_ENTRIES: OutboxEntry[] = [];

async function fetchPage(threadId: string, query: { after?: number; before?: number }): Promise<MessagesPage> {
	const { data, error } = await apiClient.GET("/api/v1/masterchief/threads/{threadId}/messages", {
		params: { path: { threadId }, query: { ...query, limit: PAGE_LIMIT } },
	});
	if (error) throw apiErrorException(error);
	return data;
}

function merge(current: MasterChiefMessage[], incoming: MasterChiefMessage[]) {
	const bySequence = new Map(current.map((message) => [message.sequence, message]));
	for (const message of incoming) bySequence.set(message.sequence, message);
	return [...bySequence.values()].sort((a, b) => a.sequence - b.sequence);
}

function failureOf(error: unknown): OutboxFailure | "retry" {
	const code = apiErrorCode(error);
	if (code === "MASTERCHIEF_DENIED") return "denied";
	if (code === "MASTERCHIEF_MESSAGE_KEY_REUSED") return "conflict";
	if (code) return "failed";
	return "retry";
}

/**
 * The home thread as the daemon stores it, plus this window's unconfirmed sends.
 * Messages are read by sequence only; a cursor the daemon no longer knows
 * reloads the newest page rather than guessing what was missed.
 */
export function useMasterChiefThread(threadId: string, canWrite: boolean) {
	const [messages, setMessages] = useState<MasterChiefMessage[]>([]);
	const [hasOlder, setHasOlder] = useState(false);
	const [loaded, setLoaded] = useState(false);
	const [error, setError] = useState<unknown>(null);
	const [loadingOlder, setLoadingOlder] = useState(false);
	const head = useRef(0);
	const catchingUp = useRef(false);
	const sending = useRef(new Set<string>());
	const outbox = useMasterChiefOutbox((state) => state.outbox[threadId] ?? NO_ENTRIES);
	const { enqueue, update, remove } = useMasterChiefOutbox.getState();

	const accept = useCallback((page: MessagesPage, replace: boolean) => {
		head.current = Math.max(page.head, replace ? 0 : head.current);
		setMessages((current) => merge(replace ? [] : current, page.messages));
		if (replace) setHasOlder(page.hasOlder);
		const keys = page.messages.flatMap((message) => message.clientKey ? [message.clientKey] : []);
		if (keys.length > 0) remove(threadId, keys);
	}, [remove, threadId]);

	const reload = useCallback(async () => {
		try {
			accept(await fetchPage(threadId, {}), true);
			setError(null);
			setLoaded(true);
		} catch (err) {
			setError(err);
		}
	}, [accept, threadId]);

	const catchUp = useCallback(async () => {
		if (catchingUp.current) return;
		catchingUp.current = true;
		try {
			for (;;) {
				const page = await fetchPage(threadId, { after: head.current });
				if (page.resync) {
					accept(page, true);
					break;
				}
				accept(page, false);
				if (!page.hasNewer) break;
			}
			setError(null);
		} catch (err) {
			setError(err);
		} finally {
			catchingUp.current = false;
		}
	}, [accept, threadId]);

	const loadOlder = useCallback(async () => {
		const first = messages[0];
		if (!first || loadingOlder) return;
		setLoadingOlder(true);
		try {
			const page = await fetchPage(threadId, { before: first.sequence });
			setMessages((current) => merge(current, page.messages));
			setHasOlder(page.hasOlder);
		} catch (err) {
			setError(err);
		} finally {
			setLoadingOlder(false);
		}
	}, [loadingOlder, messages, threadId]);

	const deliver = useCallback(async (entry: OutboxEntry) => {
		if (sending.current.has(entry.clientKey)) return;
		sending.current.add(entry.clientKey);
		update(threadId, entry.clientKey, { state: "pending", failure: undefined });
		try {
			const { data, error: postError } = await apiClient.POST("/api/v1/masterchief/threads/{threadId}/messages", {
				params: { path: { threadId } },
				body: { clientKey: entry.clientKey, text: entry.text, ...(entry.replyToId ? { replyToId: entry.replyToId } : {}) },
			});
			if (postError) throw postError;
			setMessages((current) => merge(current, [data.message]));
			remove(threadId, [entry.clientKey]);
			void catchUp();
		} catch (err) {
			const failure = failureOf(err);
			update(threadId, entry.clientKey, { state: "failed", failure: failure === "retry" ? "failed" : failure });
		} finally {
			sending.current.delete(entry.clientKey);
		}
	}, [catchUp, remove, threadId, update]);

	const send = useCallback((text: string, replyToId?: string) => {
		void deliver(enqueue(threadId, text, replyToId));
	}, [deliver, enqueue, threadId]);

	useEffect(() => {
		head.current = 0;
		setMessages([]);
		setLoaded(false);
		void reload();
	}, [reload]);

	useEffect(() => {
		if (!loaded) return;
		const timer = window.setInterval(() => void catchUp(), REFRESH_MS);
		const onFocus = () => void catchUp();
		window.addEventListener("focus", onFocus);
		return () => {
			window.clearInterval(timer);
			window.removeEventListener("focus", onFocus);
		};
	}, [catchUp, loaded]);

	useEffect(() => {
		if (!loaded || !canWrite) return;
		for (const entry of useMasterChiefOutbox.getState().outbox[threadId] ?? []) {
			if (entry.state === "pending") void deliver(entry);
		}
	}, [canWrite, deliver, loaded, threadId]);

	const discard = useCallback((clientKey: string) => remove(threadId, [clientKey]), [remove, threadId]);

	return { messages, outbox, hasOlder, loaded, error, loadingOlder, loadOlder, reload, catchUp, send, retry: deliver, discard };
}
