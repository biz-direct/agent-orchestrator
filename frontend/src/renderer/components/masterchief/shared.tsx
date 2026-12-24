import { useTranslation } from "react-i18next";
import { apiErrorCode, apiErrorDetails, apiErrorRequestId } from "../../lib/api-client";

const DENIED_KEYS = {
	not_active: "masterchief.denied.not_active",
	paused: "masterchief.denied.paused",
	scope_denied: "masterchief.denied.scope_denied",
	channel_denied: "masterchief.denied.channel_denied",
	agent_caller: "masterchief.denied.agent_caller",
	unsupported_consultation: "masterchief.denied.unsupported_consultation",
	no_certified_model: "masterchief.denied.no_certified_model",
	no_consent: "masterchief.denied.no_consent",
} as const;

export const AVAILABILITY_KEYS = {
	active: "masterchief.availability.active",
	busy: "masterchief.availability.busy",
	cold: "masterchief.availability.cold",
	stopped: "masterchief.availability.stopped",
	absent: "masterchief.availability.absent",
	unsupported: "masterchief.availability.unsupported",
	uncertain: "masterchief.availability.uncertain",
} as const;

const REASON_KEYS = {
	no_orchestrator: "masterchief.reason.no_orchestrator",
	idle: "masterchief.reason.idle",
	working: "masterchief.reason.working",
	waiting_input: "masterchief.reason.waiting_input",
	hibernated: "masterchief.reason.hibernated",
	parked: "masterchief.reason.parked",
	no_live_controller: "masterchief.reason.no_live_controller",
	terminated: "masterchief.reason.terminated",
	exited: "masterchief.reason.exited",
	moved: "masterchief.reason.moved",
	start_failed: "masterchief.reason.start_failed",
	starting: "masterchief.reason.starting",
	status_checking: "masterchief.reason.status_checking",
	status_unavailable: "masterchief.reason.status_unavailable",
	terminal_mode: "masterchief.reason.terminal_mode",
	ambiguous_candidates: "masterchief.reason.ambiguous_candidates",
	no_signal: "masterchief.reason.no_signal",
	sessions_unreadable: "masterchief.reason.sessions_unreadable",
} as const;

type DeniedReason = keyof typeof DENIED_KEYS;

function isDeniedReason(reason: unknown): reason is DeniedReason {
	return typeof reason === "string" && Object.hasOwn(DENIED_KEYS, reason);
}

export function reasonKey(reason: string) {
	return Object.hasOwn(REASON_KEYS, reason) ? REASON_KEYS[reason as keyof typeof REASON_KEYS] : "masterchief.reason.other";
}

/** The safe explanation of a failed MasterChief call: a refusal reason, a stale version, or neither. */
export function masterChiefFailure(error: unknown): { kind: "denied" | "conflict" | "failed"; reason?: DeniedReason; requestId?: string } {
	const envelope = error instanceof Error ? error.cause : error;
	const code = apiErrorCode(envelope);
	const requestId = apiErrorRequestId(envelope);
	if (code === "MASTERCHIEF_DENIED") {
		const reason = apiErrorDetails(envelope)?.reason;
		return { kind: "denied", reason: isDeniedReason(reason) ? reason : undefined, requestId };
	}
	if (code === "MASTERCHIEF_VERSION_CONFLICT") return { kind: "conflict", requestId };
	return { kind: "failed", requestId };
}

export function FailureNotice({ error }: { error: unknown }) {
	const { t } = useTranslation();
	const failure = masterChiefFailure(error);
	const text = failure.kind === "denied"
		? (failure.reason ? t(DENIED_KEYS[failure.reason]) : t("masterchief.denied.generic"))
		: failure.kind === "conflict" ? t("masterchief.conflict") : t("masterchief.failed");
	return (
		<div role="alert" className="flex flex-col gap-0.5">
			<p className="text-sm text-foreground">{text}</p>
			{failure.requestId ? <p className="font-mono text-caption text-passive">{t("masterchief.requestId", { id: failure.requestId })}</p> : null}
		</div>
	);
}

export const CATEGORY_KEYS = {
	urgent: "masterchief.category.urgent",
	decision: "masterchief.category.decision",
	informational: "masterchief.category.informational",
	background: "masterchief.category.background",
} as const;

const REPORT_STATE_KEYS = {
	blocked: "masterchief.state.blocked",
	needs_input: "masterchief.state.needs_input",
	stuck: "masterchief.state.stuck",
	silent: "masterchief.state.silent",
	done: "masterchief.state.done",
	checkpoint: "masterchief.state.checkpoint",
	waiting: "masterchief.state.waiting",
} as const;

export function reportStateKey(state: string) {
	return Object.hasOwn(REPORT_STATE_KEYS, state) ? REPORT_STATE_KEYS[state as keyof typeof REPORT_STATE_KEYS] : "masterchief.state.other";
}
