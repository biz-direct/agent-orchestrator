import { useNavigate } from "@tanstack/react-router";
import type { TFunction } from "i18next";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Label } from "@/components/ui/label";
import { ConfirmDialog } from "../ConfirmDialog";
import {
	type MasterChiefConsultation,
	useCancelMasterChiefConsultation,
	useConfirmMasterChiefConsultation,
	usePrepareMasterChiefConsultation,
} from "../../hooks/useMasterChief";
import { apiErrorCode, apiErrorDetails } from "../../lib/api-client";
import { WakeAction } from "./MasterChiefInstruct";
import { FailureNotice } from "./shared";

type Candidate = { projectId: string; projectName: string };
type Target = MasterChiefConsultation["targets"][number];

const TARGET_KEYS = {
	prepared: "masterchief.consult.target.prepared",
	held: "masterchief.consult.target.held",
	claimed: "masterchief.consult.target.asking",
	submitted: "masterchief.consult.target.asking",
	timed_out: "masterchief.consult.target.timedOut",
	answered: "masterchief.consult.target.answered",
	unanswered: "masterchief.consult.target.unanswered",
	unavailable: "masterchief.consult.target.unavailable",
	unsupported: "masterchief.consult.target.unsupported",
	recorded: "masterchief.consult.target.recorded",
	failed: "masterchief.consult.target.failed",
	cancelled: "masterchief.consult.target.cancelled",
	uncertain: "masterchief.consult.target.uncertain",
} as const;

const REASON_KEYS = {
	wake_required: "masterchief.consult.reason.wake_required",
	busy: "masterchief.consult.reason.busy",
	target_changed: "masterchief.consult.reason.target_changed",
	no_current_target: "masterchief.consult.reason.no_current_target",
	round_ended: "masterchief.consult.reason.round_ended",
	answer_timed_out: "masterchief.consult.reason.answer_timed_out",
	interrupted: "masterchief.consult.reason.interrupted",
	cancelled: "masterchief.consult.reason.cancelled",
	cancelled_after_asking: "masterchief.consult.reason.cancelled_after_asking",
	paused: "masterchief.consult.reason.paused",
	unsupported_consultation: "masterchief.consult.reason.unsupported",
	uncertified: "masterchief.consult.reason.uncertified",
	no_consent: "masterchief.consult.reason.no_consent",
	capacity_held: "masterchief.consult.reason.capacity_held",
	confinement_unconfirmed: "masterchief.consult.reason.confinement_unconfirmed",
	attempts_spent: "masterchief.consult.reason.attempts_spent",
	recorded_only: "masterchief.consult.reason.recorded_only",
	no_answer: "masterchief.consult.reason.no_answer",
	answer_unsaved: "masterchief.consult.reason.answer_unsaved",
	provider_failed: "masterchief.consult.reason.provider_failed",
	expired: "masterchief.consult.reason.expired",
} as const;

function reasonText(t: TFunction, reason: string | undefined) {
	return t(REASON_KEYS[(reason ?? "") as keyof typeof REASON_KEYS] ?? "masterchief.consult.reason.other");
}

function details(error: unknown) {
	const envelope = error instanceof Error ? error.cause : error;
	return { code: apiErrorCode(envelope), details: apiErrorDetails(envelope) ?? {} };
}

function newKey() {
	return `consult:${crypto.randomUUID()}`;
}

/** Asks the projects a saved operator message names, each from a read-only copy of its own conversation, after a reviewed confirmation. */
export function ConsultAction({ messageId, text, consultations, paused, ready }: { messageId: string; text: string; consultations: MasterChiefConsultation[]; paused: boolean; ready: boolean }) {
	const { t } = useTranslation();
	const prepare = usePrepareMasterChiefConsultation();
	const confirm = useConfirmMasterChiefConsultation();
	const [clientKey, setClientKey] = useState(newKey);
	const [candidates, setCandidates] = useState<Candidate[] | null>(null);
	const [chosen, setChosen] = useState<string[]>([]);
	const [preview, setPreview] = useState<MasterChiefConsultation | null>(null);
	const [recordedOnly, setRecordedOnly] = useState(false);
	const [stale, setStale] = useState(false);
	const latest = consultations.filter((c) => c.questionMessageId === messageId && c.confirmedAt).sort((a, b) => b.createdAt.localeCompare(a.createdAt))[0];

	const start = (projectIds?: string[]) => {
		setStale(false);
		prepare.mutate({ clientKey, messageId, projectIds }, {
			onSuccess: (consultation) => {
				setCandidates(null);
				setRecordedOnly(consultation.recorded);
				setPreview(consultation);
			},
			onError: (error) => {
				const { code, details: d } = details(error);
				if (code === "MASTERCHIEF_TARGET_AMBIGUOUS") {
					setCandidates(Array.isArray(d.candidates) ? (d.candidates as Candidate[]) : []);
					setChosen([]);
					prepare.reset();
				}
			},
		});
	};

	const ask = () => {
		if (!preview) return;
		confirm.mutate({ consultation: preview, recordedOnly }, {
			onSuccess: () => {
				setPreview(null);
				setClientKey(newKey());
			},
			onError: (error) => {
				if (details(error).code === "MASTERCHIEF_CONSULTATION_STALE") {
					setPreview(null);
					setStale(true);
					setClientKey(newKey());
					confirm.reset();
				}
			},
		});
	};

	const toggle = (projectId: string, on: boolean) => setChosen((current) => on ? [...current, projectId] : current.filter((id) => id !== projectId));
	return (
		<>
			{latest?.state !== "open" ? (
				<Button disabled={paused || !ready} loading={prepare.isPending} loadingLabel={t("masterchief.consult.preparing")} onClick={() => start()} size="xs" type="button" variant="secondary">
					{latest ? t("masterchief.consult.again") : t("masterchief.consult.button")}
				</Button>
			) : null}
			{stale ? <span className="text-caption text-muted-foreground" role="status">{t("masterchief.consult.stale")}</span> : null}
			{prepare.isError ? <FailureNotice error={prepare.error} /> : null}
			{latest ? <ConsultTray consultation={latest} paused={paused} /> : null}
			<ConfirmDialog
				confirmDisabled={chosen.length === 0}
				confirmLabel={t("masterchief.consult.choose")}
				description={t("masterchief.consult.chooseBody")}
				onConfirm={() => start(chosen)}
				onOpenChange={(open) => { if (!open) setCandidates(null); }}
				open={candidates !== null}
				title={t("masterchief.consult.chooseTitle")}
			>
				<div className="flex flex-col gap-2">
					{candidates?.map((c) => (
						<div className="flex items-center gap-2" key={c.projectId}>
							<Checkbox checked={chosen.includes(c.projectId)} id={`consult-${messageId}-${c.projectId}`} onCheckedChange={(on) => toggle(c.projectId, on === true)} />
							<Label htmlFor={`consult-${messageId}-${c.projectId}`}>{c.projectName}</Label>
						</div>
					))}
				</div>
			</ConfirmDialog>
			<ConfirmDialog
				busy={confirm.isPending}
				busyLabel={t("masterchief.consult.asking")}
				confirmLabel={recordedOnly ? t("masterchief.consult.confirmRecorded") : t("masterchief.consult.confirm")}
				description={t("masterchief.consult.previewBody")}
				error={confirm.isError ? t("masterchief.consult.failed") : null}
				onConfirm={ask}
				onOpenChange={(open) => { if (!open) { setPreview(null); confirm.reset(); } }}
				open={preview !== null}
				title={t("masterchief.consult.previewTitle")}
			>
				{preview ? <Preview consultation={preview} onRecordedOnly={setRecordedOnly} recordedOnly={recordedOnly} text={text} /> : null}
			</ConfirmDialog>
		</>
	);
}

function Preview({ consultation, text, recordedOnly, onRecordedOnly }: { consultation: MasterChiefConsultation; text: string; recordedOnly: boolean; onRecordedOnly: (on: boolean) => void }) {
	const { t, i18n } = useTranslation();
	const expires = new Intl.DateTimeFormat(i18n.language, { timeStyle: "short" }).format(new Date(consultation.expiresAt));
	return (
		<div className="flex flex-col gap-2">
			<p className="rounded-md bg-muted px-3 py-2 text-sm whitespace-pre-wrap text-foreground">{text}</p>
			<ul className="flex flex-col gap-1">
				{consultation.targets.map((target) => (
					<li className="text-sm text-foreground" key={target.id}>
						{target.projectName}
						<span className="ms-2 text-caption text-muted-foreground">{targetText(t, target, true)}</span>
					</li>
				))}
			</ul>
			<p className="text-xs text-muted-foreground">{t("masterchief.consult.previewScope")}</p>
			<div className="flex items-center gap-2">
				<Checkbox checked={recordedOnly} disabled={consultation.recorded} id={`consult-recorded-${consultation.id}`} onCheckedChange={(on) => onRecordedOnly(on === true)} />
				<Label htmlFor={`consult-recorded-${consultation.id}`}>{t("masterchief.consult.recordedOnly")}</Label>
			</div>
			<p className="text-xs text-muted-foreground">{t("masterchief.consult.previewExpires", { time: expires })}</p>
		</div>
	);
}

function targetText(t: TFunction, target: Target, preview = false) {
	if (preview && target.state === "prepared") return t("masterchief.consult.target.willAsk");
	const key = TARGET_KEYS[target.state as keyof typeof TARGET_KEYS] ?? TARGET_KEYS.failed;
	return t(key, { reason: reasonText(t, target.reason) });
}

function ConsultTray({ consultation, paused }: { consultation: MasterChiefConsultation; paused: boolean }) {
	const { t } = useTranslation();
	const navigate = useNavigate();
	const cancel = useCancelMasterChiefConsultation();
	const open = consultation.state === "open";
	return (
		<div className="flex w-full flex-col gap-1" role="status">
			{consultation.targets.map((target) => (
				<div className="flex flex-wrap items-center gap-2" key={target.id}>
					<span className="text-caption text-foreground">{target.projectName}</span>
					<span className="text-caption text-muted-foreground">{targetText(t, target)}</span>
					{target.late ? <span className="text-caption text-muted-foreground">{t("masterchief.consult.late")}</span> : null}
					{open && target.state === "held" && target.reason === "wake_required"
						? <WakeAction paused={paused} projectId={target.projectId} projectName={target.projectName} /> : null}
					{target.state === "unsupported" || target.state === "unavailable" ? (
						<Button onClick={() => void navigate({ to: "/projects/$projectId", params: { projectId: target.projectId } })} size="xs" type="button" variant="quiet">
							{t("masterchief.wake.openProject", { project: target.projectName })}
						</Button>
					) : null}
				</div>
			))}
			{open ? (
				<div>
					<Button loading={cancel.isPending} loadingLabel={t("masterchief.consult.stopping")} onClick={() => cancel.mutate({ consultation })} size="xs" type="button" variant="ghost">
						{t("masterchief.consult.stop")}
					</Button>
				</div>
			) : null}
			{cancel.isError ? <FailureNotice error={cancel.error} /> : null}
		</div>
	);
}
