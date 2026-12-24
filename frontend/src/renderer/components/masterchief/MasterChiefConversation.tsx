import { useNavigate } from "@tanstack/react-router";
import { type KeyboardEvent, useEffect, useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import { Label } from "@/components/ui/label";
import { Textarea } from "@/components/ui/textarea";
import { ConfirmDialog } from "../ConfirmDialog";
import {
	type MasterChiefChair,
	type MasterChiefConsultation,
	type MasterChiefIntent,
	type MasterChiefRequest,
	useAskMasterChief,
	useCancelMasterChiefRequest,
	useMasterChiefChair,
	useMasterChiefConsultations,
	useMasterChiefIntents,
	useMasterChiefRequests,
	useSetMasterChiefChair,
} from "../../hooks/useMasterChief";
import { type MasterChiefMessage, useMasterChiefThread } from "../../hooks/useMasterChiefThread";
import { type OutboxEntry, useMasterChiefOutbox } from "../../stores/masterchief-outbox-store";
import { ConsultAction } from "./MasterChiefConsult";
import { InstructAction } from "./MasterChiefInstruct";
import { FailureNotice } from "./shared";

const BOTTOM_SLACK_PX = 32;

const FAILURE_KEYS = {
	denied: "masterchief.thread.failedDenied",
	conflict: "masterchief.thread.failedConflict",
	failed: "masterchief.thread.failed",
} as const;

type Instructing = { intents: MasterChiefIntent[]; paused: boolean };
type Consulting = { consultations: MasterChiefConsultation[]; paused: boolean; ready: boolean };

type Asking = { chair: MasterChiefChair | undefined; requests: MasterChiefRequest[]; paused: boolean; onAsk: (messageId: string) => void; onCancel: (id: string) => void };

const ENDED_KEYS = {
	failed: "masterchief.ask.ended.failed",
	refused: "masterchief.ask.ended.refused",
	cancelled: "masterchief.ask.ended.cancelled",
	interrupted: "masterchief.ask.ended.interrupted",
} as const;

const ASK_REASON_KEYS = {
	no_consent: "masterchief.ask.reason.no_consent",
	no_certified_model: "masterchief.ask.reason.uncertified",
	uncertified: "masterchief.ask.reason.uncertified",
	confinement_unconfirmed: "masterchief.ask.reason.confinement_unconfirmed",
	invalid_answer: "masterchief.ask.reason.invalid_answer",
	provider_failed: "masterchief.ask.reason.provider_failed",
	evidence_unreadable: "masterchief.ask.reason.evidence_unreadable",
	cancelled: "masterchief.ask.reason.cancelled",
	paused: "masterchief.ask.reason.paused",
	restarted: "masterchief.ask.reason.restarted",
	concurrency_full: "masterchief.ask.reason.concurrency_full",
	window_exhausted: "masterchief.ask.reason.window_exhausted",
	no_enforceable_bound: "masterchief.ask.reason.no_enforceable_bound",
} as const;

function askReasonKey(reason: string | undefined) {
	return ASK_REASON_KEYS[(reason ?? "") as keyof typeof ASK_REASON_KEYS] ?? ASK_REASON_KEYS.provider_failed;
}

export function MasterChiefConversation({ threadId, paused, askable = false, instructable = false, consultable = false }: { threadId: string; paused: boolean; askable?: boolean; instructable?: boolean; consultable?: boolean }) {
	const { t } = useTranslation();
	const thread = useMasterChiefThread(threadId, !paused);
	const chair = useMasterChiefChair(askable);
	const requests = useMasterChiefRequests(askable);
	const intents = useMasterChiefIntents(instructable);
	const instructing: Instructing | null = instructable ? { intents: intents.data ?? [], paused } : null;
	const consultations = useMasterChiefConsultations(consultable);
	const ask = useAskMasterChief();
	const cancel = useCancelMasterChiefRequest();
	const setChair = useSetMasterChiefChair();
	const [consentFor, setConsentFor] = useState<string | null>(null);
	const startAsk = (messageId: string) => {
		if (!chair.data?.consented) {
			setConsentFor(messageId);
			return;
		}
		ask.mutate({ clientKey: `ask:${crypto.randomUUID()}`, messageId });
	};
	const consentAndAsk = () => {
		const messageId = consentFor;
		const current = chair.data;
		if (!messageId || !current) return;
		setChair.mutate({ expectedVersion: current.version, harness: current.harness, model: current.model, consent: true }, {
			onSuccess: () => {
				setConsentFor(null);
				ask.mutate({ clientKey: `ask:${crypto.randomUUID()}`, messageId });
			},
		});
	};
	const answered = (requests.data ?? []).filter((r) => r.state === "answered").length;
	const { catchUp } = thread;
	useEffect(() => {
		if (answered > 0) void catchUp();
	}, [answered, catchUp]);
	const asking: Asking | null = askable ? {
		chair: chair.data, requests: requests.data ?? [], paused, onAsk: startAsk, onCancel: (id) => cancel.mutate(id),
	} : null;
	const chairReady = Boolean(chair.data?.consented) && chair.data?.certification !== "failed" && chair.data?.certification !== "unavailable";
	const consulting: Consulting | null = consultable ? { consultations: consultations.data ?? [], paused, ready: chairReady } : null;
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
			<p className="text-xs text-muted-foreground">{askable ? t("masterchief.ask.note") : t("masterchief.thread.savedOnly")}</p>
			{askable && (chair.data?.certification === "failed" || chair.data?.certification === "unavailable") ? (
				<p className="text-xs text-muted-foreground" role="status">{t("masterchief.ask.unavailable")}</p>
			) : null}
			{ask.isError ? <FailureNotice error={ask.error} /> : null}
			{cancel.isError ? <FailureNotice error={cancel.error} /> : null}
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
						{thread.messages.map((message) => <SavedMessage asking={asking} consulting={consulting} instructing={instructing} key={message.id} message={message} />)}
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
			<ConfirmDialog
				busy={setChair.isPending}
				busyLabel={t("masterchief.chair.saving")}
				confirmLabel={t("masterchief.ask.consentConfirm")}
				description={t("masterchief.ask.consentBody", { harness: "Claude Code" })}
				error={setChair.isError ? t("masterchief.ask.consentFailed") : null}
				onConfirm={consentAndAsk}
				onOpenChange={(open) => { if (!open) setConsentFor(null); }}
				open={consentFor !== null}
				title={t("masterchief.ask.consentTitle")}
			/>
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

function SavedMessage({ message, asking, instructing, consulting }: { message: MasterChiefMessage; asking: Asking | null; instructing: Instructing | null; consulting: Consulting | null }) {
	const { t } = useTranslation();
	const author = message.authorKind === "operator" ? t("masterchief.thread.you")
		: message.authorKind === "project" ? t("masterchief.consult.answerFrom", { project: message.authorLabel })
			: t("masterchief.thread.chief");
	const request = asking?.requests.find((r) => r.questionMessageId === message.id);
	return (
		<li className="flex flex-col gap-1">
			<MessageHeader at={message.createdAt} author={author} />
			{message.claims?.length ? <Claims claims={message.claims} /> : <p className="text-sm whitespace-pre-wrap text-foreground">{message.text}</p>}
			{message.authorKind === "operator" ? (
				<div className="flex flex-wrap items-center gap-2">
					<span className="text-caption text-passive">{t("masterchief.thread.saved")}</span>
					{asking ? <AskState asking={asking} messageId={message.id} request={request} /> : null}
					{instructing ? <InstructAction intents={instructing.intents} messageId={message.id} paused={instructing.paused} /> : null}
					{consulting ? <ConsultAction consultations={consulting.consultations} messageId={message.id} paused={consulting.paused} ready={consulting.ready} text={message.text} /> : null}
				</div>
			) : null}
			{message.provenance?.late ? <span className="text-caption text-muted-foreground">{t("masterchief.consult.lateAnswer")}</span> : null}
		</li>
	);
}

function AskState({ asking, messageId, request }: { asking: Asking; messageId: string; request: MasterChiefRequest | undefined }) {
	const { t } = useTranslation();
	const usable = asking.chair && asking.chair.certification !== "failed" && asking.chair.certification !== "unavailable";
	if (request && (request.state === "queued" || request.state === "running")) {
		return (
			<>
				<span className="text-caption text-muted-foreground" role="status">{t("masterchief.ask.answering")}</span>
				<Button onClick={() => asking.onCancel(request.id)} size="xs" type="button" variant="ghost">{t("masterchief.ask.cancel")}</Button>
			</>
		);
	}
	if (request?.state === "answered") return null;
	return (
		<>
			{request ? <span className="text-caption text-muted-foreground" role="status">{t(ENDED_KEYS[request.state as keyof typeof ENDED_KEYS] ?? ENDED_KEYS.failed, { reason: t(askReasonKey(request.reason)) })}</span> : null}
			<Button disabled={asking.paused || !usable} onClick={() => asking.onAsk(messageId)} size="xs" type="button" variant="secondary">
				{request ? t("masterchief.ask.again") : t("masterchief.ask.button")}
			</Button>
		</>
	);
}

function Claims({ claims }: { claims: NonNullable<MasterChiefMessage["claims"]> }) {
	const { t, i18n } = useTranslation();
	const navigate = useNavigate();
	const format = new Intl.DateTimeFormat(i18n.language, { dateStyle: "medium", timeStyle: "short" });
	return (
		<ul className="flex flex-col gap-2">
			{claims.map((claim, index) => (
				<li className="flex flex-col gap-1" key={`${index}:${claim.text}`}>
					<p className="text-sm text-foreground">
						{claim.text}
						{claim.kind === "inference" ? <span className="ms-2 text-caption text-muted-foreground">{t("masterchief.ask.kind.inference")}</span>
							: claim.kind === "unknown" ? <span className="ms-2 text-caption text-muted-foreground">{t("masterchief.ask.kind.unknown")}</span> : null}
					</p>
					{claim.evidence.length > 0 ? (
						<div className="flex flex-wrap items-center gap-1">
							{claim.evidence.map((e) => {
								const label = t("masterchief.ask.source", { name: e.sessionName || e.projectName, when: format.format(new Date(e.at)) });
								return e.sessionId ? (
									<Button
										key={e.id}
										onClick={() => void navigate({ to: "/projects/$projectId/sessions/$sessionId", params: { projectId: e.projectId, sessionId: e.sessionId ?? "" } })}
										size="xs"
										type="button"
										variant="quiet"
									>
										{label}
									</Button>
								) : (
									<span className="text-caption text-muted-foreground" key={e.id}>{label}</span>
								);
							})}
						</div>
					) : null}
				</li>
			))}
		</ul>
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
