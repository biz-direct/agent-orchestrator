import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { useRef } from "react";
import { useTranslation } from "react-i18next";
import { usePromptSessions, useRolePromptSessions, type PromptRole } from "../hooks/usePromptViews";
import { apiErrorException } from "../lib/api-error-exception";
import { clientForSessionHost } from "../lib/host-clients";
import { sessionNavigateTarget } from "../lib/navigate-to-session";
import { isOrchestratorSession, type WorkspaceSession } from "../types/workspace";
import { SessionList } from "./settings/PromptApplyNotice";
import { Button } from "./ui/button";

// Built-in instructions out of date (fork #247). A session records the shape of
// the built-in prompt it was launched fresh with; the daemon reports whether the
// current built-in text differs. Only that flag reaches here, never the text.

/**
 * Starts a fresh fork of a worker whose agent gets the conversation as text,
 * and opens it. The daemon refuses before anything starts when this agent
 * can't be given one.
 */
function useStartFreshWithHandoff(session: WorkspaceSession) {
	const { t } = useTranslation();
	const navigate = useNavigate();
	const queryClient = useQueryClient();
	// The id of a start whose outcome isn't known yet. A retry sends it again,
	// so the daemon returns the fork the first request made instead of a second.
	const requestId = useRef<string | null>(null);
	return useMutation({
		mutationFn: async () => {
			requestId.current ??= crypto.randomUUID();
			// A request that fails to send or gets no answer throws here and keeps the id.
			const { data, error, response } = await clientForSessionHost(session.hostId).POST("/api/v1/sessions/{sessionId}/fork", {
				params: { path: { sessionId: session.id } },
				body: { clientRequestId: requestId.current, textHandoff: true },
			});
			if (error || !data) {
				// A 4xx is a definite answer: no fork was made under this id, or
				// its earlier start can't be returned (CLIENT_REQUEST_INCOMPLETE),
				// so the next click starts over. A 5xx may have made the fork.
				const status = response?.status ?? 0;
				if (status >= 400 && status < 500) requestId.current = null;
				throw apiErrorException(error, t("builtinPrompt.startFreshFailed"));
			}
			return data;
		},
		onSuccess: (data) => {
			requestId.current = null;
			void queryClient.invalidateQueries({ queryKey: ["session-fork-options"] });
			void navigate(sessionNavigateTarget(session.workspaceId, data.sessionId, session.hostId));
		},
	});
}

/**
 * One neutral line under a session's top bar when its agent runs older built-in
 * instructions. A worker can start fresh with a handoff; an orchestrator only
 * learns that a replacement starts without this conversation's memory.
 */
export function BuiltinPromptSessionNotice({ session, hostId }: { session: WorkspaceSession; hostId?: string }) {
	const role: PromptRole = isOrchestratorSession(session) ? "orchestrator" : "worker";
	const sessions = usePromptSessions(role, undefined, hostId);
	const outOfDate = sessions.data?.some((entry) => entry.sessionId === session.id && entry.builtinOutOfDate) === true;
	if (!outOfDate) return null;
	return <BuiltinPromptSessionLine session={session} orchestrator={role === "orchestrator"} />;
}

function BuiltinPromptSessionLine({ session, orchestrator }: { session: WorkspaceSession; orchestrator: boolean }) {
	const { t } = useTranslation();
	const start = useStartFreshWithHandoff(session);
	return (
		<div className="relative z-chrome shrink-0 px-3 pt-2">
			<div
				role="status"
				data-testid="builtin-prompt-session-notice"
				className="flex flex-wrap items-center gap-x-3 gap-y-1.5 rounded-md bg-input/30 px-3 py-1.5"
			>
				<p className="min-w-0 flex-[1_1_16rem] text-xs leading-snug text-muted-foreground">
					{t("builtinPrompt.outOfDate")}
					{orchestrator ? ` ${t("builtinPrompt.orchestratorReplacement")}` : null}
				</p>
				{orchestrator ? null : (
					<Button
						type="button"
						size="sm"
						variant="secondary"
						className="ml-auto"
						disabled={start.isPending}
						onClick={() => start.mutate()}
						data-testid="builtin-prompt-start-fresh"
					>
						{start.isPending ? t("builtinPrompt.startingFresh") : t("builtinPrompt.startFresh")}
					</Button>
				)}
				{start.error ? (
					<p className="basis-full text-xs text-destructive" data-testid="builtin-prompt-start-fresh-error">
						{start.error.message}
					</p>
				) : null}
			</div>
		</div>
	);
}

/** Settings > Prompts: the running sessions whose agents use older built-in instructions. */
export function BuiltinPromptOutOfDateSessions({ hostId }: { hostId?: string }) {
	const { t } = useTranslation();
	const roles: PromptRole[] = ["orchestrator", "worker"];
	const lists = useRolePromptSessions(roles, undefined, hostId);
	const affected = roles
		.map((role, index) => ({ role, sessions: (lists[index]?.data ?? []).filter((session) => session.builtinOutOfDate) }))
		.filter((entry) => entry.sessions.length > 0);
	if (affected.length === 0) return null;
	return (
		<div role="status" className="flex flex-col gap-2 rounded-md bg-input/30 px-3 py-2" data-testid="builtin-prompt-out-of-date">
			<p className="text-xs text-muted-foreground">{t("builtinPrompt.outOfDateSessions")}</p>
			{affected.map((entry) => (
				<SessionList key={entry.role} role={entry.role} sessions={entry.sessions} hostId={hostId} hideUnknown />
			))}
		</div>
	);
}
