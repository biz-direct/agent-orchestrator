import { useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { useSendToSessionWorker } from "../hooks/useSendToSessionWorker";
import { useSidebarChromeClearanceRef } from "../hooks/useSidebarChromeGeometry";
import { isLinuxPlatform, isMacPlatform } from "../lib/platform";
import { cn } from "../lib/utils";
import { sidebarOccupiesLayout, useUiStore } from "../stores/ui-store";
import { workerHostUnreachable, type WorkspaceSession } from "../types/workspace";
import { SessionTabsTopbar } from "./PageTopbar";
import { SessionTopbarPortal } from "./SessionTopbarPortal";
import { Button } from "./ui/button";
import { Label } from "./ui/label";
import { Textarea } from "./ui/textarea";
import { WorkerHostMark, workerHostPoolChoiceText } from "./WorkerHostMark";

const isMac = isMacPlatform();
const isLinux = isLinuxPlatform();

type SendState = { kind: "idle" } | { kind: "sending" } | { kind: "sent" } | { kind: "failed"; message: string };

/**
 * A remote worker's surface when its live views cannot be shown: its server
 * is unreachable, or no longer paired with this computer. A reachable worker
 * shows its conversation and terminal from the server (SessionRouteView). This
 * says where the worker runs, with the status it last reported, and keeps the
 * one control that reaches it: a message, sent through this computer's daemon,
 * which forwards it. The top bar keeps the session's own actions when given.
 */
export function RemoteWorkerPane({
	session,
	topbarActions,
}: {
	session: WorkspaceSession & { workerHost: NonNullable<WorkspaceSession["workerHost"]> };
	topbarActions?: ReactNode;
}) {
	const { t } = useTranslation();
	const isSidebarOpen = useUiStore(sidebarOccupiesLayout);
	const clearanceRef = useSidebarChromeClearanceRef<HTMLDivElement>(isMac);
	const send = useSendToSessionWorker(session);
	const [draft, setDraft] = useState("");
	const [state, setState] = useState<SendState>({ kind: "idle" });
	const unreachable = workerHostUnreachable(session);
	const host = session.workerHost.name;
	const canSend = !unreachable && draft.trim().length > 0 && state.kind !== "sending";

	const submit = async () => {
		if (!canSend) return;
		const message = draft.trim();
		setState({ kind: "sending" });
		try {
			await send(message, t("workerHost.pane.sendFailed"));
			setDraft("");
			setState({ kind: "sent" });
		} catch (error) {
			setState({ kind: "failed", message: error instanceof Error ? error.message : t("workerHost.pane.sendFailed") });
		}
	};

	return (
		<div className="flex h-full min-h-0 flex-col" data-testid="remote-worker-pane">
			<SessionTopbarPortal>
				<SessionTabsTopbar
					actions={topbarActions}
					clearanceClassName={cn(
						isMac && "session-topbar-titlebar-clearance-mac",
						!isSidebarOpen && isLinux && "session-topbar-titlebar-clearance-linux",
					)}
					clearanceRef={clearanceRef}
					tabs={
						<div className="flex h-full min-w-0 items-center gap-1.5 px-3 text-control text-foreground">
							<span className="truncate">{session.title}</span>
						</div>
					}
				/>
			</SessionTopbarPortal>
			<div className="flex min-h-0 flex-1 items-center justify-center overflow-y-auto p-6">
				<form
					className="flex w-full max-w-[640px] flex-col gap-4"
					onSubmit={(event) => {
						event.preventDefault();
						void submit();
					}}
				>
					<div className="flex flex-col gap-1">
						<WorkerHostMark className="text-xs" variant="label" workerHost={session.workerHost} />
						<h2 className="text-subtitle font-semibold text-foreground">{t("workerHost.pane.title", { host })}</h2>
						<p className="text-sm text-muted-foreground">
							{unreachable ? t("workerHost.pane.unreachableHint", { host }) : t("workerHost.pane.description")}
						</p>
						{session.workerHost.poolChoice ? (
							<p className="text-xs text-muted-foreground" data-testid="remote-worker-pool-choice">
								{workerHostPoolChoiceText(session.workerHost.poolChoice, t)}
							</p>
						) : null}
					</div>
					<div className="flex flex-col gap-2">
						<Label htmlFor={`remote-worker-message-${session.id}`}>{t("workerHost.pane.messageLabel")}</Label>
						<Textarea
							disabled={unreachable}
							id={`remote-worker-message-${session.id}`}
							onChange={(event) => {
								setDraft(event.target.value);
								if (state.kind === "sent" || state.kind === "failed") setState({ kind: "idle" });
							}}
							onKeyDown={(event) => {
								if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) {
									event.preventDefault();
									void submit();
								}
							}}
							placeholder={t("workerHost.pane.messagePlaceholder")}
							value={draft}
						/>
						<div className="flex min-h-8 items-center justify-end gap-3">
							{state.kind === "failed" ? (
								<span className="min-w-0 flex-1 text-xs text-destructive" role="alert">{state.message}</span>
							) : state.kind === "sent" ? (
								<span className="min-w-0 flex-1 text-xs text-muted-foreground" role="status">{t("workerHost.pane.sent")}</span>
							) : null}
							<Button disabled={!canSend} size="sm" type="submit" variant="primary">
								{state.kind === "sending" ? t("workerHost.pane.sending") : t("workerHost.pane.send")}
							</Button>
						</div>
					</div>
				</form>
			</div>
		</div>
	);
}
