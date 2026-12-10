import { SEND_MESSAGE_MAX_BYTES } from "../../../../packages/shared/review/review-messages";
import { apiErrorException } from "../lib/api-error-exception";
import type { WorkspaceSession } from "../types/workspace";
import { clientForSessionHost } from "../lib/host-clients";
import { useCloudCp } from "./useCloudCp";

/**
 * The longest message useSendToSessionWorker can deliver to this session, in
 * UTF-8 bytes: only /send (a terminal session or a remote worker) has a limit. Cloud and chat
 * messages have none, so this is undefined for them.
 */
export function sessionWorkerMessageMaxBytes(session: Pick<WorkspaceSession, "cloud" | "mode" | "workerHost">): number | undefined {
	return session.cloud || (session.mode === "chat" && !session.workerHost) ? undefined : SEND_MESSAGE_MAX_BYTES;
}

/**
 * Sends a message to the session's worker agent the way its mode takes one:
 * Cloud through the control plane, a chat session as a conversation message,
 * a terminal session or a remote worker as typed input.
 */
export function useSendToSessionWorker(session: WorkspaceSession, hostId?: string) {
	const { client: cloudClient } = useCloudCp();
	return async (message: string, fallbackError: string) => {
		if (session.cloud) {
			await cloudClient.sendSessionMessage(session.cloud.orgId, session.id, { text: message });
			return;
		}
		// A remote worker takes messages through the daemon's send route, which
		// forwards them to its server; its conversation is not read here yet.
		if (session.mode === "chat" && !session.workerHost) {
			const { error } = await clientForSessionHost(hostId).POST("/api/v1/sessions/{sessionId}/conversation/messages", {
				params: { path: { sessionId: session.id } },
				body: { text: message, clientMessageId: crypto.randomUUID() },
			});
			if (error) throw apiErrorException(error, fallbackError);
			return;
		}
		const { error } = await clientForSessionHost(hostId).POST("/api/v1/sessions/{sessionId}/send", {
			params: { path: { sessionId: session.id } },
			body: { message, userAuthored: true },
		});
		if (error) throw apiErrorException(error, fallbackError);
	};
}
