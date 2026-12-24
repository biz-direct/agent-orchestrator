import { useNavigate } from "@tanstack/react-router";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import { Label } from "@/components/ui/label";
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group";
import { ConfirmDialog } from "../ConfirmDialog";
import {
	type MasterChiefIntent,
	type MasterChiefWakeOffer,
	useCancelMasterChiefIntent,
	useConfirmMasterChiefIntent,
	useMasterChiefIntents,
	usePrepareMasterChiefInstruction,
	usePrepareMasterChiefWake,
	useReconcileMasterChiefIntent,
} from "../../hooks/useMasterChief";
import { apiErrorCode, apiErrorDetails } from "../../lib/api-client";
import { FailureNotice } from "./shared";

type Candidate = { projectId: string; projectName: string };
type Refusal = { projectId: string; projectName: string; reason: string; wake: string };

const INTENT_REASON_KEYS = {
	wake_required: "masterchief.instruct.reason.wake_required",
	target_changed: "masterchief.instruct.reason.target_changed",
	permissions_changed: "masterchief.instruct.reason.permissions_changed",
	already_awake: "masterchief.instruct.reason.already_awake",
	expired: "masterchief.instruct.reason.expired",
	paused: "masterchief.instruct.reason.paused",
	handoff_unconfirmed: "masterchief.instruct.reason.handoff_unconfirmed",
	interrupted: "masterchief.instruct.reason.interrupted",
	resume_failed: "masterchief.instruct.reason.resume_failed",
	abandoned: "masterchief.instruct.reason.abandoned",
	cancelled: "masterchief.instruct.reason.cancelled",
	no_current_target: "masterchief.instruct.reason.no_current_target",
} as const;

const PROGRESS_KEYS = {
	accepted: "masterchief.instruct.progress.accepted",
	started: "masterchief.instruct.progress.started",
	completed: "masterchief.instruct.progress.completed",
} as const;

const GUIDANCE_KEYS = {
	restore: "masterchief.wake.guidance.restore",
	create: "masterchief.wake.guidance.create",
	manual: "masterchief.wake.guidance.manual",
	none: "masterchief.wake.guidance.none",
} as const;

function intentReasonKey(reason: string | undefined) {
	return INTENT_REASON_KEYS[(reason ?? "") as keyof typeof INTENT_REASON_KEYS] ?? "masterchief.instruct.reason.other";
}

function details(error: unknown) {
	const envelope = error instanceof Error ? error.cause : error;
	return { code: apiErrorCode(envelope), details: apiErrorDetails(envelope) ?? {} };
}

function newKey(prefix: string) {
	return `${prefix}:${crypto.randomUUID()}`;
}

/** Sends one saved operator message, word for word, to one project orchestrator after a reviewed confirmation. */
export function InstructAction({ messageId, intents, paused }: { messageId: string; intents: MasterChiefIntent[]; paused: boolean }) {
	const { t } = useTranslation();
	const prepare = usePrepareMasterChiefInstruction();
	const confirm = useConfirmMasterChiefIntent();
	const cancel = useCancelMasterChiefIntent();
	const reconcile = useReconcileMasterChiefIntent();
	const [clientKey, setClientKey] = useState(() => newKey("instruct"));
	const [candidates, setCandidates] = useState<Candidate[] | null>(null);
	const [chosen, setChosen] = useState("");
	const [preview, setPreview] = useState<MasterChiefIntent | null>(null);
	const [refusal, setRefusal] = useState<Refusal | null>(null);
	const [staleReason, setStaleReason] = useState<string | null>(null);
	const latest = intents.filter((i) => i.kind === "instruct" && i.messageId === messageId).sort((a, b) => b.createdAt.localeCompare(a.createdAt))[0];

	const start = (projectId?: string) => {
		setRefusal(null);
		setStaleReason(null);
		prepare.mutate({ clientKey, messageId, projectId }, {
			onSuccess: (intent) => {
				setCandidates(null);
				setPreview(intent);
			},
			onError: (error) => {
				const { code, details: d } = details(error);
				if (code === "MASTERCHIEF_TARGET_AMBIGUOUS") {
					const list = Array.isArray(d.candidates) ? (d.candidates as Candidate[]) : [];
					setCandidates(list);
					setChosen(list[0]?.projectId ?? "");
					prepare.reset();
				} else if (code === "MASTERCHIEF_TARGET_UNAVAILABLE") {
					setCandidates(null);
					setRefusal({ projectId: String(d.projectId ?? ""), projectName: String(d.projectName ?? ""), reason: String(d.reason ?? ""), wake: String(d.wake ?? "") });
					prepare.reset();
				}
			},
		});
	};

	const send = () => {
		if (!preview) return;
		confirm.mutate(preview, {
			onSuccess: () => {
				setPreview(null);
				setClientKey(newKey("instruct"));
			},
			onError: (error) => {
				const { code, details: d } = details(error);
				if (code === "MASTERCHIEF_INTENT_STALE") {
					setStaleReason(String(d.reason ?? ""));
					setClientKey(newKey("instruct"));
					confirm.reset();
				}
			},
		});
	};

	const canSend = !latest || !["confirmed", "handed_off", "uncertain"].includes(latest.state);
	return (
		<>
			{latest ? <IntentStatus intent={latest} /> : null}
			{latest?.state === "uncertain" ? (
				<>
					<Button loading={reconcile.isPending} loadingLabel={t("masterchief.instruct.checking")} onClick={() => reconcile.mutate(latest)} size="xs" type="button" variant="secondary">
						{t("masterchief.instruct.checkAgain")}
					</Button>
					<Button onClick={() => cancel.mutate(latest)} size="xs" type="button" variant="ghost">{t("masterchief.instruct.abandon")}</Button>
				</>
			) : null}
			{canSend ? (
				<Button disabled={paused} loading={prepare.isPending} loadingLabel={t("masterchief.instruct.preparing")} onClick={() => start()} size="xs" type="button" variant="secondary">
					{latest ? t("masterchief.instruct.sendAgain") : t("masterchief.instruct.button")}
				</Button>
			) : null}
			{refusal ? <RefusalNotice paused={paused} refusal={refusal} /> : null}
			{staleReason !== null ? (
				<span className="text-caption text-muted-foreground" role="status">{t("masterchief.instruct.stale", { reason: t(intentReasonKey(staleReason)) })}</span>
			) : null}
			{prepare.isError ? <FailureNotice error={prepare.error} /> : null}
			{reconcile.isError ? <FailureNotice error={reconcile.error} /> : null}
			<ConfirmDialog
				confirmDisabled={!chosen}
				confirmLabel={t("masterchief.instruct.choose")}
				description={t("masterchief.instruct.chooseBody")}
				onConfirm={() => start(chosen)}
				onOpenChange={(open) => { if (!open) setCandidates(null); }}
				open={candidates !== null}
				title={t("masterchief.instruct.chooseTitle")}
			>
				{candidates?.length ? (
					<RadioGroup aria-label={t("masterchief.instruct.chooseTitle")} onValueChange={setChosen} value={chosen}>
						{candidates.map((c) => (
							<div className="flex items-center gap-2" key={c.projectId}>
								<RadioGroupItem id={`instruct-${messageId}-${c.projectId}`} value={c.projectId} />
								<Label htmlFor={`instruct-${messageId}-${c.projectId}`}>{c.projectName}</Label>
							</div>
						))}
					</RadioGroup>
				) : (
					<p className="text-sm text-muted-foreground">{t("masterchief.instruct.noCandidates")}</p>
				)}
			</ConfirmDialog>
			<ConfirmDialog
				busy={confirm.isPending}
				busyLabel={t("masterchief.instruct.sending")}
				confirmLabel={t("masterchief.instruct.confirm")}
				description={t("masterchief.instruct.previewBody")}
				error={confirm.isError ? t("masterchief.instruct.failed") : null}
				onConfirm={send}
				onOpenChange={(open) => { if (!open) { setPreview(null); confirm.reset(); } }}
				open={preview !== null}
				title={t("masterchief.instruct.previewTitle", { project: preview?.projectName ?? "" })}
			>
				{preview ? <PreviewBody intent={preview} /> : null}
			</ConfirmDialog>
		</>
	);
}

function PreviewBody({ intent }: { intent: MasterChiefIntent }) {
	const { t, i18n } = useTranslation();
	const expires = new Intl.DateTimeFormat(i18n.language, { timeStyle: "short" }).format(new Date(intent.expiresAt));
	return (
		<div className="flex flex-col gap-2">
			<p className="rounded-md bg-muted px-3 py-2 text-sm whitespace-pre-wrap text-foreground">{intent.text}</p>
			<p className="text-xs text-muted-foreground">{t("masterchief.instruct.previewScope")}</p>
			<p className="text-xs text-muted-foreground">{t("masterchief.instruct.previewExpires", { time: expires })}</p>
		</div>
	);
}

function IntentStatus({ intent }: { intent: MasterChiefIntent }) {
	const { t } = useTranslation();
	let text: string;
	switch (intent.state) {
		case "prepared":
			return null;
		case "confirmed":
			text = t("masterchief.instruct.state.confirmed", { project: intent.projectName });
			break;
		case "handed_off":
			text = intent.progress && Object.hasOwn(PROGRESS_KEYS, intent.progress)
				? t(PROGRESS_KEYS[intent.progress as keyof typeof PROGRESS_KEYS], { project: intent.projectName })
				: t("masterchief.instruct.state.handedOff", { project: intent.projectName });
			break;
		case "uncertain":
			text = t("masterchief.instruct.state.uncertain", { project: intent.projectName });
			break;
		default:
			text = t("masterchief.instruct.state.ended", { project: intent.projectName, reason: t(intentReasonKey(intent.reason)) });
	}
	return <span className="text-caption text-muted-foreground" role="status">{text}</span>;
}

function RefusalNotice({ refusal, paused }: { refusal: Refusal; paused: boolean }) {
	const { t } = useTranslation();
	return (
		<span className="flex flex-wrap items-center gap-2">
			<span className="text-caption text-muted-foreground" role="status">
				{t("masterchief.instruct.refused", { project: refusal.projectName, reason: t(intentReasonKey(refusal.reason)) })}
			</span>
			{refusal.wake === "resume" ? <WakeAction paused={paused} projectId={refusal.projectId} projectName={refusal.projectName} /> : null}
		</span>
	);
}

/** Resumes one named sleeping orchestrator after a reviewed confirmation; every other state gets guidance only. */
export function WakeAction({ projectId, projectName, paused }: { projectId: string; projectName: string; paused: boolean }) {
	const { t } = useTranslation();
	const navigate = useNavigate();
	const prepare = usePrepareMasterChiefWake();
	const confirm = useConfirmMasterChiefIntent();
	const [clientKey] = useState(() => newKey("wake"));
	const [offer, setOffer] = useState<MasterChiefWakeOffer | null>(null);
	const [result, setResult] = useState<MasterChiefIntent | null>(null);
	const [staleReason, setStaleReason] = useState<string | null>(null);
	const intent = offer?.intent;
	const intents = useMasterChiefIntents(result !== null);
	const reconcile = useReconcileMasterChiefIntent();
	const listed = intents.data?.find((item) => item.id === result?.id);
	const current = listed && result && listed.version > result.version ? listed : result;

	const wake = () => {
		if (!intent) return;
		confirm.mutate(intent, {
			onSuccess: (done) => {
				setOffer(null);
				setResult(done);
			},
			onError: (error) => {
				const { code, details: d } = details(error);
				if (code === "MASTERCHIEF_INTENT_STALE") {
					setOffer(null);
					setStaleReason(String(d.reason ?? ""));
					confirm.reset();
				}
			},
		});
	};

	if (current) {
		if (current.state === "confirmed") {
			return <span className="text-caption text-muted-foreground" role="status">{t("masterchief.wake.waking")}</span>;
		}
		if (current.state === "handed_off") {
			return <span className="text-caption text-muted-foreground" role="status">{t("masterchief.wake.done", { project: projectName })}</span>;
		}
		return (
			<span className="flex flex-wrap items-center gap-2">
				<span className="text-caption text-muted-foreground" role="status">
					{t("masterchief.wake.ended", { project: projectName, reason: t(intentReasonKey(current.reason)) })}
				</span>
				{current.state === "uncertain" ? (
					<Button loading={reconcile.isPending} loadingLabel={t("masterchief.instruct.checking")} onClick={() => reconcile.mutate(current, { onSuccess: setResult })} size="xs" type="button" variant="quiet">
						{t("masterchief.instruct.checkAgain")}
					</Button>
				) : null}
			</span>
		);
	}
	if (staleReason !== null) {
		return <span className="text-caption text-muted-foreground" role="status">{t("masterchief.wake.stale", { reason: t(intentReasonKey(staleReason)) })}</span>;
	}
	if (offer && offer.kind !== "resume") {
		return (
			<span className="flex flex-wrap items-center gap-2">
				<span className="text-caption text-muted-foreground" role="status">
					{t(GUIDANCE_KEYS[offer.kind as keyof typeof GUIDANCE_KEYS] ?? GUIDANCE_KEYS.manual, { project: projectName })}
				</span>
				<Button onClick={() => void navigate({ to: "/projects/$projectId", params: { projectId } })} size="xs" type="button" variant="quiet">
					{t("masterchief.wake.openProject", { project: projectName })}
				</Button>
			</span>
		);
	}
	return (
		<>
			<Button
				disabled={paused}
				loading={prepare.isPending}
				loadingLabel={t("masterchief.wake.preparing")}
				onClick={() => prepare.mutate({ clientKey, projectId }, { onSuccess: setOffer })}
				size="xs"
				type="button"
				variant="secondary"
			>
				{t("masterchief.wake.button", { project: projectName })}
			</Button>
			{prepare.isError ? <FailureNotice error={prepare.error} /> : null}
			<ConfirmDialog
				busy={confirm.isPending}
				busyLabel={t("masterchief.wake.waking")}
				confirmLabel={t("masterchief.wake.confirm")}
				description={t("masterchief.wake.body", { project: projectName })}
				error={confirm.isError ? t("masterchief.wake.failed") : null}
				onConfirm={wake}
				onOpenChange={(open) => { if (!open) { setOffer(null); confirm.reset(); } }}
				open={Boolean(intent) && offer?.kind === "resume"}
				title={t("masterchief.wake.title", { project: projectName })}
			/>
		</>
	);
}
