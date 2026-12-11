import { useTranslation } from "react-i18next";
import { Pause, Play, RotateCcw, TriangleAlert } from "@/components/app-icons";
import { canWakeSession, parkedStatusDetail, useWakeInFlight, useWakeSession } from "../lib/session-parking";
import { cn } from "../lib/utils";
import { sessionParked, type WorkspaceSession } from "../types/workspace";
import { Button } from "./ui/button";

/**
 * A parked worker's state where its conversation is shown: why it is parked
 * (and when it wakes) with a Wake action, or, after a wake that could not
 * resume the conversation, the reason with a retry. Viewing it never wakes a
 * terminal worker; only Wake or a message does. Self-gating, so the terminal
 * and the chat can mount it unconditionally.
 *
 * `terminal` is a strip across the top of the saved terminal; `composer` is a
 * row on the top edge of the chat box, like the restore row.
 */
export function ParkedSessionNotice({
	session,
	hostId,
	placement,
}: {
	session: WorkspaceSession;
	hostId?: string;
	placement: "terminal" | "composer";
}) {
	const { t } = useTranslation();
	const target = { id: session.id, hostId: hostId ?? session.hostId };
	const wake = useWakeSession(target);
	const waking = useWakeInFlight(target);
	if (!sessionParked(session) || !session.parked) return null;
	const failed = Boolean(session.parked.wakeFailedAt);
	const detail = parkedStatusDetail(session, t);
	const title = failed ? t("displayStatus.wakeFailed") : t("displayStatus.parked");
	// A request that failed before the daemon could mark the session (offline,
	// refused) has no reason on the session yet, so it is shown here.
	const requestError = !failed && wake.error instanceof Error ? wake.error.message : undefined;
	const Icon = failed ? TriangleAlert : Pause;
	const action = canWakeSession(session) ? (
		<Button
			className="shrink-0"
			disabled={waking}
			onClick={() => wake.mutate()}
			size={placement === "terminal" ? "sm" : "xs"}
			type="button"
			variant="secondary"
		>
			{failed ? <RotateCcw aria-hidden="true" className="size-icon-sm" /> : <Play aria-hidden="true" className="size-icon-sm" />}
			{waking ? t("parking.waking") : failed ? t("parking.retryWake") : t("parking.wake")}
		</Button>
	) : null;

	if (placement === "composer") {
		return (
			<section aria-label={title} className="chat-composer-tasks" data-testid="parked-session-notice">
				<div className="flex h-8 min-w-0 items-center gap-2">
					<Icon aria-hidden="true" className={cn("size-icon-sm shrink-0", failed ? "text-status-needs-you" : "text-muted-foreground")} />
					<span className="min-w-0 flex-1 truncate text-xs" role={failed || requestError ? "alert" : "status"} title={requestError ?? detail}>
						<span className={cn("font-medium", failed ? "text-status-needs-you" : "text-foreground")}>{title}</span>
						{requestError ?? detail ? <span className={requestError ? "text-destructive" : "text-muted-foreground"}> · {requestError ?? detail}</span> : null}
					</span>
					{action}
				</div>
			</section>
		);
	}

	return (
		<div className="shrink-0 border-b border-border bg-surface px-4 py-2" data-testid="parked-session-notice">
			<div className="flex min-h-control-board flex-wrap items-center gap-3">
				<Icon aria-hidden="true" className={cn("size-icon-sm shrink-0", failed ? "text-status-needs-you" : "text-muted-foreground")} />
				<div className="min-w-0 flex-1" role={failed ? "alert" : "status"}>
					<div className={cn("text-control font-medium", failed ? "text-status-needs-you" : "text-foreground")}>
						{title}
						{!failed && detail ? <span className="font-normal text-muted-foreground"> · {detail}</span> : null}
					</div>
					{failed && detail !== t("parking.wakeFailedHelp") ? (
						<div className="mt-0.5 break-words font-mono text-xs text-foreground">{detail}</div>
					) : null}
					<div className="mt-0.5 break-words text-xs text-muted-foreground">
						{failed ? t("parking.wakeFailedHelp") : t("parking.parkedHelp")}
					</div>
					{requestError ? <div className="mt-1 text-xs text-destructive" role="alert">{requestError}</div> : null}
				</div>
				{action}
			</div>
		</div>
	);
}
