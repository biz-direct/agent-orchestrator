import { useTranslation } from "react-i18next";
import { ArrowLeftRight, Hourglass, TriangleAlert } from "@/components/app-icons";
import { cn } from "../lib/utils";
import type { WorkspaceSession } from "../types/workspace";

/** A time later today as its clock time, a later one with its weekday too. */
export function formatLimitTime(at: string | undefined, now: Date, locale: string): string | null {
	if (!at) return null;
	const time = new Date(at);
	if (!Number.isFinite(time.getTime())) return null;
	const sameDay = time.toDateString() === now.toDateString();
	return new Intl.DateTimeFormat(locale, sameDay ? { hour: "numeric", minute: "2-digit" } : { weekday: "short", hour: "numeric", minute: "2-digit" }).format(time);
}

/**
 * A terminal session's usage-limit wait, as a strip across the top of its
 * terminal: AO moving it to an account with room, waiting for the reset and
 * when it continues it, or that it will not continue it on its own and why.
 * Self-gating, so the terminal can mount it unconditionally.
 */
export function UsageLimitNotice({ session, now = new Date() }: { session: WorkspaceSession; now?: Date }) {
	const { t, i18n } = useTranslation();
	const limit = session.usageLimit;
	if (!limit || session.isTerminated) return null;
	const stopped = limit.phase === "stopped";
	const resume = formatLimitTime(limit.resumeAt, now, i18n.language);
	const reset = formatLimitTime(limit.resetsAt, now, i18n.language);
	let detail: string;
	if (limit.phase === "moving") detail = t("usageLimit.moving");
	else if (limit.phase === "pending") detail = t("usageLimit.checking");
	else if (stopped) detail = t("usageLimit.stopped");
	else if (limit.automatic) detail = resume ? t("usageLimit.resumesAt", { time: resume }) : t("usageLimit.resumesAfterReset");
	else detail = reset ? t("usageLimit.resetsAt", { time: reset }) : t("usageLimit.resetUnknown");
	const help = stopped ? t("usageLimit.stoppedHelp") : limit.automatic ? t("usageLimit.automaticHelp") : t("usageLimit.manualHelp");
	const Icon = stopped ? TriangleAlert : limit.phase === "moving" ? ArrowLeftRight : Hourglass;
	return (
		<div className="shrink-0 border-b border-border bg-surface px-4 py-2" data-testid="usage-limit-notice">
			<div className="flex min-h-control-board flex-wrap items-center gap-3">
				<Icon aria-hidden="true" className={cn("size-icon-sm shrink-0", stopped ? "text-status-needs-you" : "text-muted-foreground")} />
				<div className="min-w-0 flex-1" role={stopped ? "alert" : "status"}>
					<div className={cn("text-control font-medium", stopped ? "text-status-needs-you" : "text-foreground")}>
						{t("usageLimit.title")}
						<span className="font-normal text-muted-foreground"> · {detail}</span>
					</div>
					{stopped && limit.stopReason ? <div className="mt-0.5 break-words text-xs text-foreground">{limit.stopReason}</div> : null}
					{stopped && reset ? <div className="mt-0.5 text-xs text-muted-foreground">{t("usageLimit.resetsAt", { time: reset })}</div> : null}
					<div className="mt-0.5 break-words text-xs text-muted-foreground">{help}</div>
				</div>
			</div>
		</div>
	);
}
