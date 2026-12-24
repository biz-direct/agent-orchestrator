import { create } from "zustand";

const STORAGE_KEY = "ao.masterchief.outbox";
const MAX_ENTRIES = 50;

export type OutboxFailure = "denied" | "conflict" | "failed";

/** A message the daemon has not confirmed yet. Its clientKey is reused on every retry. */
export type OutboxEntry = {
	clientKey: string;
	text: string;
	replyToId?: string;
	state: "pending" | "failed";
	failure?: OutboxFailure;
	createdAt: string;
};

type Stored = { drafts: Record<string, string>; outbox: Record<string, OutboxEntry[]> };

function isEntry(value: unknown): value is OutboxEntry {
	if (!value || typeof value !== "object") return false;
	const entry = value as Record<string, unknown>;
	return typeof entry.clientKey === "string" && typeof entry.text === "string" && typeof entry.createdAt === "string"
		&& (entry.state === "pending" || entry.state === "failed");
}

function load(): Stored {
	try {
		const saved = JSON.parse(window.localStorage.getItem(STORAGE_KEY) ?? "null") as Partial<Stored> | null;
		const drafts = Object.fromEntries(Object.entries(saved?.drafts ?? {}).filter((entry): entry is [string, string] => typeof entry[1] === "string"));
		const outbox = Object.fromEntries(Object.entries(saved?.outbox ?? {})
			.map(([thread, entries]) => [thread, Array.isArray(entries) ? entries.filter(isEntry) : []] as const));
		return { drafts, outbox };
	} catch {
		return { drafts: {}, outbox: {} };
	}
}

function persist(state: Stored) {
	try {
		window.localStorage.setItem(STORAGE_KEY, JSON.stringify(state));
	} catch {}
}

type OutboxState = Stored & {
	setDraft: (threadId: string, text: string) => void;
	enqueue: (threadId: string, text: string, replyToId?: string) => OutboxEntry;
	update: (threadId: string, clientKey: string, change: Pick<OutboxEntry, "state" | "failure">) => void;
	remove: (threadId: string, clientKeys: string[]) => void;
};

function newClientKey() {
	return `desktop:${crypto.randomUUID()}`;
}

/**
 * Per-thread drafts and unconfirmed sends, kept across reloads and restarts so a
 * retry after a lost response reuses the same clientKey and cannot save twice.
 */
export const useMasterChiefOutbox = create<OutboxState>((set, get) => {
	const write = (next: Stored) => {
		persist(next);
		set(next);
	};
	return {
		...load(),
		setDraft: (threadId, text) => {
			const { drafts, outbox } = get();
			const { [threadId]: _previous, ...others } = drafts;
			write({ outbox, drafts: text ? { ...others, [threadId]: text } : others });
		},
		enqueue: (threadId, text, replyToId) => {
			const entry: OutboxEntry = { clientKey: newClientKey(), text, state: "pending", createdAt: new Date().toISOString(), ...(replyToId ? { replyToId } : {}) };
			const { drafts, outbox } = get();
			write({ drafts, outbox: { ...outbox, [threadId]: [...(outbox[threadId] ?? []), entry].slice(-MAX_ENTRIES) } });
			return entry;
		},
		update: (threadId, clientKey, change) => {
			const { drafts, outbox } = get();
			const entries = outbox[threadId] ?? [];
			write({ drafts, outbox: { ...outbox, [threadId]: entries.map((entry) => entry.clientKey === clientKey ? { ...entry, ...change } : entry) } });
		},
		remove: (threadId, clientKeys) => {
			const { drafts, outbox } = get();
			const gone = new Set(clientKeys);
			const entries = outbox[threadId] ?? [];
			if (!entries.some((entry) => gone.has(entry.clientKey))) return;
			write({ drafts, outbox: { ...outbox, [threadId]: entries.filter((entry) => !gone.has(entry.clientKey)) } });
		},
	};
});
