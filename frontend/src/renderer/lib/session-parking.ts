import { useIsMutating, useMutation, useQueryClient } from "@tanstack/react-query";
import type { TFunction } from "i18next";
import { AoError } from "../../../../packages/shared/telemetry/ao-error";
import { conversationQueryKey } from "../hooks/useConversation";
import { workspaceQueryKeyForHost } from "../hooks/useWorkspaceQuery";
import { appI18n, type MessageKey } from "../i18n";
import { isBotSession } from "./bots";
import { apiErrorCode, apiErrorDetails, apiErrorMessage } from "./api-client";
import { clientForSessionHost } from "./host-clients";
import {
	isOrchestratorSession,
	sessionIsActive,
	sessionParked,
	type SessionParking,
	type WorkspaceSession,
} from "../types/workspace";

const PARK_REASON_KEYS: Record<string, MessageKey> = {
	manual: "parking.reason.manual",
	done: "parking.reason.done",
	idle: "parking.reason.idle",
	pressure: "parking.reason.pressure",
};

const PARK_REFUSAL_KEYS: Record<string, MessageKey> = {
	working: "parking.refused.working",
	command: "parking.refused.command",
	approval: "parking.refused.approval",
	starting: "parking.refused.starting",
	resume: "parking.refused.resume",
	kind: "parking.refused.kind",
};

/** Why the worker is parked: its note when it has one, else the reason. */
export function parkedReasonText(parked: SessionParking, t: TFunction = appI18n.t): string {
	const note = parked.note?.trim();
	if (note) return note;
	const key = PARK_REASON_KEYS[parked.reason];
	return key ? t(key) : parked.reason;
}

/**
 * When a parked worker wakes by itself: the time alone today, with the date
 * for any other day.
 */
export function formatWakeTime(iso: string, now: Date = new Date(), locale = appI18n.language): string | undefined {
	const at = new Date(iso);
	if (!Number.isFinite(at.getTime())) return undefined;
	const sameDay = at.toDateString() === now.toDateString();
	return new Intl.DateTimeFormat(locale || undefined, sameDay
		? { hour: "numeric", minute: "2-digit" }
		: { month: "short", day: "numeric", hour: "numeric", minute: "2-digit" }).format(at);
}

/**
 * The muted detail a parked worker's status carries on its card and hover
 * card: the reason or note, then any wake time. A failed wake says why
 * instead, in the daemon's words.
 */
export function parkedStatusDetail(
	session: Pick<WorkspaceSession, "parked" | "isTerminated" | "status">,
	t: TFunction = appI18n.t,
	now: Date = new Date(),
): string | undefined {
	if (!sessionParked(session) || !session.parked) return undefined;
	const parked = session.parked;
	if (parked.wakeFailedAt) return parked.wakeError?.trim() || t("parking.wakeFailedHelp");
	const parts = [parkedReasonText(parked, t)];
	const wakeTime = parked.wakeAt ? formatWakeTime(parked.wakeAt, now) : undefined;
	if (wakeTime) parts.push(t("parking.wakesAt", { time: wakeTime }));
	return parts.join(" · ");
}

/**
 * Whether the desktop offers Park for this session: a live local worker whose
 * agent is running. A busy worker still offers it; the daemon refuses with
 * the reason, which the action shows.
 */
export function canParkSession(session: WorkspaceSession | undefined): boolean {
	return Boolean(
		session &&
			!session.hostId &&
			!session.cloud &&
			!session.workerHost &&
			!isOrchestratorSession(session) &&
			!isBotSession(session) &&
			sessionIsActive(session) &&
			!session.parked &&
			!session.needsResume &&
			session.provisionState !== "provisioning" &&
			session.provisionState !== "failed" &&
			session.activity?.state !== "exited",
	);
}

/** Whether the desktop offers Wake: a parked worker it can reach. */
export function canWakeSession(session: WorkspaceSession | undefined): boolean {
	return Boolean(session && sessionParked(session) && !session.cloud && !session.workerHost);
}

/** A park or wake the daemon refused, in the app's words. */
export function parkingErrorMessage(error: unknown, t: TFunction = appI18n.t): string {
	const code = apiErrorCode(error);
	if (code === "SESSION_NOT_PARKABLE") {
		const reason = apiErrorDetails(error)?.reason;
		const key = typeof reason === "string" ? PARK_REFUSAL_KEYS[reason] : undefined;
		if (key) return t(key);
	}
	if (code === "SESSION_ALREADY_PARKED") return t("parking.alreadyParked");
	if (code === "SESSION_WAKE_FAILED") return t("parking.wakeFailedHelp");
	return apiErrorMessage(error, t("parking.requestFailed"));
}

function parkingError(error: unknown, t: TFunction): Error {
	return new AoError(apiErrorCode(error) ?? "SESSION_PARKING_FAILED", parkingErrorMessage(error, t), { cause: error });
}

export async function parkSession(session: Pick<WorkspaceSession, "id" | "hostId">, note?: string, t: TFunction = appI18n.t): Promise<void> {
	const { error } = await clientForSessionHost(session.hostId).POST("/api/v1/sessions/{sessionId}/park", {
		params: { path: { sessionId: session.id } },
		body: note ? { note } : {},
	});
	if (error) throw parkingError(error, t);
}

/**
 * Wakes a parked worker. One that is no longer parked (another wake, a
 * message or an opened Chat view got there first) counts as woken.
 */
export async function wakeSession(session: Pick<WorkspaceSession, "id" | "hostId">, t: TFunction = appI18n.t): Promise<void> {
	const { error } = await clientForSessionHost(session.hostId).POST("/api/v1/sessions/{sessionId}/wake", {
		params: { path: { sessionId: session.id } },
	});
	if (error && apiErrorCode(error) !== "SESSION_NOT_PARKED") throw parkingError(error, t);
}

export function parkingMutationKey(action: "park" | "wake", session: Pick<WorkspaceSession, "id" | "hostId">) {
	return [`${action}-session`, session.hostId ?? "local", session.id] as const;
}

/** Whether a wake of this session is in flight from any surface. */
export function useWakeInFlight(session: Pick<WorkspaceSession, "id" | "hostId">): boolean {
	return useIsMutating({ mutationKey: parkingMutationKey("wake", session) }) > 0;
}

function useRefreshAfterParking() {
	const queryClient = useQueryClient();
	return (session: Pick<WorkspaceSession, "id" | "hostId">) =>
		Promise.all([
			queryClient.invalidateQueries({ queryKey: workspaceQueryKeyForHost(session.hostId) }),
			queryClient.invalidateQueries({ queryKey: conversationQueryKey(session.id, session.hostId) }),
		]);
}

export function useParkSession(session: Pick<WorkspaceSession, "id" | "hostId">) {
	const refresh = useRefreshAfterParking();
	return useMutation({
		mutationKey: parkingMutationKey("park", session),
		mutationFn: (note?: string) => parkSession(session, note),
		onSettled: () => refresh(session),
	});
}

export function useWakeSession(session: Pick<WorkspaceSession, "id" | "hostId">) {
	const refresh = useRefreshAfterParking();
	return useMutation({
		mutationKey: parkingMutationKey("wake", session),
		mutationFn: () => wakeSession(session),
		onSettled: () => refresh(session),
	});
}
