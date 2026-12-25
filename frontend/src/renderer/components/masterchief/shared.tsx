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

type DeniedReason = keyof typeof DENIED_KEYS;

function isDeniedReason(reason: unknown): reason is DeniedReason {
	return typeof reason === "string" && Object.hasOwn(DENIED_KEYS, reason);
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
