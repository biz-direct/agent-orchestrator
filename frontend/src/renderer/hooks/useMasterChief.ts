import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import type { components } from "../../api/schema";
import { apiClient, apiErrorCode } from "../lib/api-client";
import { apiErrorException } from "../lib/api-error-exception";
import { isArchivedSession } from "../lib/standalone-archive";
import type { WorkspaceSummary } from "../types/workspace";

export type MasterChiefStatus = components["schemas"]["MasterChiefResponse"];
export type MasterChiefBriefing = components["schemas"]["MasterChiefBriefingResponse"];
export type StartMasterChiefRequest = components["schemas"]["StartMasterChiefAgentRequest"];

export const masterChiefQueryKey = ["masterchief"] as const;
export const masterChiefBriefingQueryKey = ["masterchief", "briefing"] as const;

const MISSING_ROUTE_CODES = new Set(["ROUTE_NOT_FOUND", "NOT_IMPLEMENTED"]);

/** Resolves to null when this daemon has no MasterChief; any other failure stays an error, never "off". */
export function useMasterChief(enabled = true) {
	return useQuery({
		queryKey: masterChiefQueryKey,
		queryFn: async (): Promise<MasterChiefStatus | null> => {
			const { data, error } = await apiClient.GET("/api/v1/masterchief");
			if (error) {
				if (MISSING_ROUTE_CODES.has(apiErrorCode(error) ?? "")) return null;
				throw apiErrorException(error);
			}
			return data.capability.version >= 1 ? data : null;
		},
		enabled,
		retry: false,
		staleTime: 30_000,
	});
}

/** The session MasterChief runs in on this computer, once it has been started. */
export function useMasterChiefSessionId(enabled = true): string | undefined {
	return useMasterChief(enabled).data?.sessionId || undefined;
}

/** MasterChief's session while this computer's session list still has it live, so the sidebar never opens a deleted one. */
export function liveMasterChiefSession(sessionId: string | undefined, workspaces: readonly WorkspaceSummary[]): string | undefined {
	if (!sessionId) return undefined;
	const live = workspaces.some((workspace) => !workspace.hostId && workspace.sessions.some((session) => session.id === sessionId && !isArchivedSession(session)));
	return live ? sessionId : undefined;
}

export function useMasterChiefBriefing(enabled: boolean) {
	return useQuery({
		queryKey: masterChiefBriefingQueryKey,
		queryFn: async (): Promise<MasterChiefBriefing> => {
			const { data, error } = await apiClient.GET("/api/v1/masterchief/briefing", { params: { query: { limit: 100 } } });
			if (error) throw apiErrorException(error);
			return data;
		},
		enabled,
		refetchInterval: 15_000,
	});
}

function useMasterChiefMutation<T>(send: (body: T) => Promise<MasterChiefStatus>) {
	const queryClient = useQueryClient();
	return useMutation({
		mutationFn: send,
		onSuccess: (data) => {
			queryClient.setQueryData(masterChiefQueryKey, data);
			void queryClient.invalidateQueries({ queryKey: masterChiefBriefingQueryKey });
		},
		onError: () => void queryClient.invalidateQueries({ queryKey: masterChiefQueryKey }),
	});
}

export function useSetMasterChiefProjects() {
	return useMasterChiefMutation(async (projects: string[]) => {
		const { data, error } = await apiClient.PUT("/api/v1/masterchief/projects", { body: { projects } });
		if (error) throw apiErrorException(error);
		return data;
	});
}

export function useStartMasterChief() {
	return useMasterChiefMutation(async (body: StartMasterChiefRequest) => {
		const { data, error } = await apiClient.POST("/api/v1/masterchief/agent", { body });
		if (error) throw apiErrorException(error);
		return data;
	});
}
