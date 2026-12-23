import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import { CircleAlert, Clock, X } from "@/components/app-icons";
import { Button } from "./ui/button";
import { Tooltip, TooltipContent, TooltipTrigger } from "./ui/tooltip";
import { apiClient } from "../lib/api-client";
import { apiErrorException } from "../lib/api-error-exception";
import { cn } from "../lib/utils";
import { queuedStartWhen, type QueuedStart } from "./TaskComposer";

/** How often the list is read while a start waits; the daemon decides when it starts. */
const QUEUED_STARTS_POLL_MS = 30_000;
/** Failed looks in a row after which a waiting start shows why (rules.LookFailuresShown). */
const LOOK_FAILURES_SHOWN = 3;
/** The server value of a start that waits for any server of its project's pool. */
const ANY_SERVER = "pool";

/** Every local project's queued starts, read once and shared by the project rows. */
export function useQueuedStarts() {
	return useQuery({
		queryKey: ["queued-starts"],
		queryFn: async (): Promise<QueuedStart[]> => {
			const { data, error } = await apiClient.GET("/api/v1/queued-starts", {});
			if (error) throw apiErrorException(error);
			return data?.queuedStarts ?? [];
		},
		refetchInterval: (query) => ((query.state.data?.length ?? 0) > 0 ? QUEUED_STARTS_POLL_MS : QUEUED_STARTS_POLL_MS * 4),
		staleTime: 10_000,
	});
}

/**
 * The tasks of one project that wait for an account with room, under its
 * sessions: "Starts at <time>" (or "Starts when an account has room") with
 * Cancel, after the server it waits for; one that ended without starting
 * shows why, with Dismiss.
 */
export function QueuedStartRows({ projectId, className }: { projectId: string; className?: string }) {
	const { t } = useTranslation();
	const queryClient = useQueryClient();
	const { data } = useQueuedStarts();
	const starts = (data ?? []).filter((start) => start.projectId === projectId);
	const refresh = () => void queryClient.invalidateQueries({ queryKey: ["queued-starts"] });
	const cancel = useMutation({
		mutationFn: async (id: string) => {
			const { error } = await apiClient.POST("/api/v1/queued-starts/{queuedStartId}/cancel", { params: { path: { queuedStartId: id } } });
			if (error) throw apiErrorException(error);
		},
		onSettled: refresh,
	});
	const dismiss = useMutation({
		mutationFn: async (id: string) => {
			const { error } = await apiClient.DELETE("/api/v1/queued-starts/{queuedStartId}", { params: { path: { queuedStartId: id } } });
			if (error) throw apiErrorException(error);
		},
		onSettled: refresh,
	});
	if (starts.length === 0) return null;
	return (
		<ul className={cn("flex flex-col gap-px pb-1", className)} aria-label={t("queuedStart.listLabel")}>
			{starts.map((start) => {
				const waiting = start.state === "queued" || start.state === "starting";
				const name = start.displayName || t("queuedStart.untitled");
				const delayed = start.state === "queued" && (start.lookFailures ?? 0) >= LOOK_FAILURES_SHOWN && Boolean(start.reason);
				const when = waiting
					? start.state === "starting" ? t("queuedStart.starting")
						: delayed ? t("queuedStart.delayed", { reason: start.reason ?? "" }) : queuedStartWhen(t, start.resetsAt)
					: start.state === "cancelled"
						? t("queuedStart.ended.cancelled", { reason: start.reason ?? "" })
						: t("queuedStart.ended.notStarted", { reason: start.reason ?? "" });
				const server = start.server
					? start.server === ANY_SERVER ? t("queuedStart.onAnyServer") : t("queuedStart.onServer", { server: start.server })
					: undefined;
				const detail = waiting && server ? `${server} · ${when}` : when;
				// A start on a server is sent from this computer, so it waits while this one sleeps.
				const note = start.state === "queued" && server ? ` ${t("queuedStart.wakeNote")}` : "";
				return (
					<li key={start.id} className="flex h-7.5 min-w-0 items-center gap-2 rounded-md px-2.5 text-xs">
						{waiting
							? <Clock aria-hidden="true" className="size-icon-sm shrink-0 text-muted-foreground" />
							: <CircleAlert aria-hidden="true" className="size-icon-sm shrink-0 text-warning" />}
						<Tooltip>
							<TooltipTrigger asChild>
								<span className="min-w-0 flex-1 truncate">
									<span className="font-medium text-foreground">{name}</span>
									<span className="text-muted-foreground"> · {detail}</span>
								</span>
							</TooltipTrigger>
							<TooltipContent side="right">{`${name} · ${detail}${note}`}</TooltipContent>
						</Tooltip>
						{start.state === "queued" ? (
							<Button
								size="xs"
								variant="ghost"
								disabled={cancel.isPending}
								onClick={() => cancel.mutate(start.id)}
							>
								{t("queuedStart.cancel")}
							</Button>
						) : !waiting ? (
							<Button
								size="icon-xs"
								variant="ghost"
								aria-label={t("queuedStart.dismiss")}
								disabled={dismiss.isPending}
								onClick={() => dismiss.mutate(start.id)}
							>
								<X aria-hidden="true" className="size-icon-xs" />
							</Button>
						) : null}
					</li>
				);
			})}
		</ul>
	);
}
