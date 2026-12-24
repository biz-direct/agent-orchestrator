import { type KeyboardEvent, useEffect, useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import { Label } from "@/components/ui/label";
import { Textarea } from "@/components/ui/textarea";
import { type MasterChiefMessage, useMasterChiefThread } from "../../hooks/useMasterChiefThread";
import { type OutboxEntry, useMasterChiefOutbox } from "../../stores/masterchief-outbox-store";
import { FailureNotice } from "./shared";

const BOTTOM_SLACK_PX = 32;

const FAILURE_KEYS = {
	denied: "masterchief.thread.failedDenied",
	conflict: "masterchief.thread.failedConflict",
	failed: "masterchief.thread.failed",
} as const;

export function MasterChiefConversation({ threadId, paused }: { threadId: string; paused: boolean }) {
	const { t } = useTranslation();
	const thread = useMasterChiefThread(threadId, !paused);
	const draft = useMasterChiefOutbox((state) => state.drafts[threadId] ?? "");
	const setDraft = useMasterChiefOutbox((state) => state.setDraft);
	const listRef = useRef<HTMLDivElement>(null);
	const atBottom = useRef(true);
	const previous = useRef({ first: 0, last: 0, height: 0, pending: 0 });
	const [unseen, setUnseen] = useState(false);

	const lastSequence = thread.messages.at(-1)?.sequence ?? 0;
	const firstSequence = thread.messages[0]?.sequence ?? 0;

	useLayoutEffect(() => {
		const list = listRef.current;
		if (!list) return;
		const before = previous.current;
		if (before.first !== 0 && firstSequence < before.first && lastSequence === before.last) {
			list.scrollTop += list.scrollHeight - before.height;
		} else if (lastSequence !== before.last || thread.outbox.length !== before.pending) {
			if (atBottom.current) list.scrollTop = list.scrollHeight;
			else if (lastSequence > before.last) setUnseen(true);
		}
		previous.current = { first: firstSequence, last: lastSequence, height: list.scrollHeight, pending: thread.outbox.length };
	}, [firstSequence, lastSequence, thread.outbox.length]);

	useEffect(() => {
		atBottom.current = true;
		setUnseen(false);
	}, [threadId]);

	const onScroll = () => {
		const list = listRef.current;
		if (!list) return;
		atBottom.current = list.scrollHeight - list.scrollTop - list.clientHeight < BOTTOM_SLACK_PX;
		if (atBottom.current) setUnseen(false);
	};

	const jumpToLatest = () => {
		const list = listRef.current;
		if (list) list.scrollTop = list.scrollHeight;
		atBottom.current = true;
		setUnseen(false);
	};

	const submit = () => {
		const text = draft.trim();
		if (!text || paused) return;
		atBottom.current = true;
		thread.send(text);
		setDraft(threadId, "");
	};

	const onKeyDown = (event: KeyboardEvent<HTMLTextAreaElement>) => {
		if (event.key === "Enter" && !event.shiftKey && !event.nativeEvent.isComposing) {
			event.preventDefault();
			submit();
		}
	};

	return (
		<section aria-labelledby="masterchief-thread" className="flex flex-col gap-3">
			<h2 id="masterchief-thread" className="text-subtitle font-semibold text-foreground">{t("masterchief.thread.heading")}</h2>
			<p className="text-xs text-muted-foreground">{t("masterchief.thread.savedOnly")}</p>
			{thread.error ? (
				<div className="flex flex-col items-start gap-2">
					<FailureNotice error={thread.error} />
					<Button onClick={() => void thread.reload()} size="sm" type="button" variant="secondary">{t("masterchief.retry")}</Button>
				</div>
			) : null}
			<div className="flex flex-col gap-2 rounded-lg bg-card">
				<div className="max-h-120 overflow-y-auto px-3 py-2" onScroll={onScroll} ref={listRef}>
					{thread.hasOlder ? (
						<div className="flex justify-center pb-2">
							<Button loading={thread.loadingOlder} loadingLabel={t("masterchief.thread.loadingOlder")} onClick={() => void thread.loadOlder()} size="sm" type="button" variant="ghost">
								{t("masterchief.thread.loadOlder")}
							</Button>
						</div>
					) : null}
					{thread.loaded && thread.messages.length === 0 && thread.outbox.length === 0 ? (
						<p className="py-6 text-center text-sm text-muted-foreground">{t("masterchief.thread.empty")}</p>
					) : null}
					<ol aria-label={t("masterchief.thread.log")} className="flex flex-col gap-3" role="log">
						{thread.messages.map((message) => <SavedMessage key={message.id} message={message} />)}
						{thread.outbox.map((entry) => (
							<UnsentMessage
								entry={entry}
								key={entry.clientKey}
								onEdit={() => {
									setDraft(threadId, draft ? `${draft}\n${entry.text}` : entry.text);
									thread.discard(entry.clientKey);
								}}
								onRetry={() => void thread.retry(entry)}
								paused={paused}
							/>
						))}
					</ol>
				</div>
				{unseen ? (
					<div className="flex justify-center pb-2">
						<Button onClick={jumpToLatest} size="sm" type="button" variant="secondary">{t("masterchief.thread.newBelow")}</Button>
					</div>
				) : null}
			</div>
			<div className="flex flex-col gap-1.5">
				<Label htmlFor="masterchief-composer">{t("masterchief.thread.composerLabel")}</Label>
				<Textarea
					aria-describedby="masterchief-composer-note"
					id="masterchief-composer"
					onChange={(event) => setDraft(threadId, event.target.value)}
					onKeyDown={onKeyDown}
					value={draft}
				/>
				<div className="flex items-center justify-between gap-3">
					<p className="text-xs text-muted-foreground" id="masterchief-composer-note">
						{paused ? t("masterchief.thread.pausedDraft") : t("masterchief.thread.enterHint")}
					</p>
					<Button disabled={paused || draft.trim() === ""} onClick={submit} size="sm" type="button" variant="primary">
						{t("masterchief.thread.save")}
					</Button>
				</div>
			</div>
		</section>
	);
}

function MessageHeader({ author, at }: { author: string; at: string }) {
	const { i18n } = useTranslation();
	const time = new Intl.DateTimeFormat(i18n.language, { dateStyle: "medium", timeStyle: "short" }).format(new Date(at));
	return (
		<div className="flex items-baseline gap-2 text-xs">
			<span className="font-medium text-foreground">{author}</span>
			<time className="text-passive" dateTime={at}>{time}</time>
		</div>
	);
}

function SavedMessage({ message }: { message: MasterChiefMessage }) {
	const { t } = useTranslation();
	const author = message.authorKind === "operator" ? t("masterchief.thread.you") : t("masterchief.thread.chief");
	return (
		<li className="flex flex-col gap-1">
			<MessageHeader at={message.createdAt} author={author} />
			<p className="text-sm whitespace-pre-wrap text-foreground">{message.text}</p>
			{message.authorKind === "operator" ? <span className="text-caption text-passive">{t("masterchief.thread.saved")}</span> : null}
		</li>
	);
}

function UnsentMessage({ entry, paused, onRetry, onEdit }: { entry: OutboxEntry; paused: boolean; onRetry: () => void; onEdit: () => void }) {
	const { t } = useTranslation();
	return (
		<li className="flex flex-col gap-1">
			<MessageHeader at={entry.createdAt} author={t("masterchief.thread.you")} />
			<p className="text-sm whitespace-pre-wrap text-muted-foreground">{entry.text}</p>
			{entry.state === "pending" ? (
				<span className="text-caption text-passive" role="status">{t("masterchief.thread.saving")}</span>
			) : (
				<div className="flex flex-wrap items-center gap-2">
					<span className="text-caption text-destructive" role="alert">{t(FAILURE_KEYS[entry.failure ?? "failed"])}</span>
					<Button disabled={paused} onClick={onRetry} size="xs" type="button" variant="secondary">{t("masterchief.thread.retry")}</Button>
					<Button onClick={onEdit} size="xs" type="button" variant="ghost">{t("masterchief.thread.edit")}</Button>
				</div>
			)}
		</li>
	);
}
