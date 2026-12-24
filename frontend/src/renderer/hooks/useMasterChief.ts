import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import type { components } from "../../api/schema";
import { apiClient, apiErrorCode } from "../lib/api-client";
import { apiErrorException } from "../lib/api-error-exception";

export type MasterChiefStatus = components["schemas"]["MasterChiefResponse"];
export type MasterChiefAvailability = components["schemas"]["MasterChiefAvailabilityResponse"];
export type MasterChiefBriefing = components["schemas"]["MasterChiefBriefingResponse"];
export type MasterChiefInbox = components["schemas"]["MasterChiefInboxResponse"];
export type MasterChiefInboxItem = components["schemas"]["MasterChiefInboxItem"];
export type MasterChiefInboxAction = components["schemas"]["UpdateMasterChiefInboxItemRequest"]["action"];
export type MasterChiefCapacity = components["schemas"]["MasterChiefCapacityResponse"];
export type MasterChiefCapacityChange = components["schemas"]["SetMasterChiefCapacityRequest"];

export const masterChiefQueryKey = ["masterchief"] as const;
export const masterChiefAvailabilityQueryKey = ["masterchief", "availability"] as const;
export const masterChiefBriefingQueryKey = ["masterchief", "briefing"] as const;
export const masterChiefInboxQueryKey = ["masterchief", "inbox"] as const;
export const masterChiefCapacityQueryKey = ["masterchief", "capacity"] as const;

const MISSING_ROUTE_CODES = new Set(["ROUTE_NOT_FOUND", "NOT_IMPLEMENTED"]);

/** Resolves to null when this daemon has no MasterChief; any other failure stays an error, never "off". */
export function useMasterChief() {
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
		retry: false,
		staleTime: 30_000,
	});
}

export function useSetMasterChiefActive() {
	const queryClient = useQueryClient();
	return useMutation({
		mutationFn: async ({ active, expectedVersion }: { active: boolean; expectedVersion: number }) => {
			const { data, error } = await apiClient.PUT("/api/v1/masterchief", { body: { active, expectedVersion } });
			if (error) throw apiErrorException(error);
			return data;
		},
		onSuccess: (data) => {
			queryClient.setQueryData(masterChiefQueryKey, data);
			void queryClient.invalidateQueries({ queryKey: masterChiefAvailabilityQueryKey });
			void queryClient.invalidateQueries({ queryKey: masterChiefBriefingQueryKey });
			void queryClient.invalidateQueries({ queryKey: masterChiefInboxQueryKey });
			void queryClient.invalidateQueries({ queryKey: masterChiefCapacityQueryKey });
		},
		onError: () => void queryClient.invalidateQueries({ queryKey: masterChiefQueryKey }),
	});
}

export function useMasterChiefAvailability(enabled: boolean) {
	return useQuery({
		queryKey: masterChiefAvailabilityQueryKey,
		queryFn: async (): Promise<MasterChiefAvailability> => {
			const { data, error } = await apiClient.GET("/api/v1/masterchief/availability", { params: { query: { limit: 100 } } });
			if (error) throw apiErrorException(error);
			return data;
		},
		enabled,
		refetchInterval: 30_000,
	});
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
		refetchInterval: 30_000,
	});
}

/** Reads a session's reports only when its drawer is open; reading wakes nothing. */
export function useMasterChiefSource(sessionId: string, enabled: boolean) {
	return useQuery({
		queryKey: ["masterchief", "source", sessionId],
		queryFn: async () => {
			const { data, error } = await apiClient.GET("/api/v1/masterchief/sources/{sessionId}", { params: { path: { sessionId } } });
			if (error) throw apiErrorException(error);
			return data;
		},
		enabled,
	});
}

export function useMasterChiefInbox(enabled: boolean) {
	return useQuery({
		queryKey: masterChiefInboxQueryKey,
		queryFn: async (): Promise<MasterChiefInbox> => {
			const { data, error } = await apiClient.GET("/api/v1/masterchief/inbox");
			if (error) throw apiErrorException(error);
			return data;
		},
		enabled,
		refetchInterval: 30_000,
	});
}

export function useUpdateMasterChiefInbox() {
	const queryClient = useQueryClient();
	return useMutation({
		mutationFn: async ({ id, action, expectedVersion, snoozeUntil }: { id: string; action: MasterChiefInboxAction; expectedVersion: number; snoozeUntil?: string }) => {
			const { data, error } = await apiClient.PUT("/api/v1/masterchief/inbox/{id}", {
				params: { path: { id } },
				body: { action, expectedVersion, ...(snoozeUntil ? { snoozeUntil } : {}) },
			});
			if (error) throw apiErrorException(error);
			return data;
		},
		onSettled: () => void queryClient.invalidateQueries({ queryKey: masterChiefInboxQueryKey }),
	});
}

export function useMasterChiefCapacity(enabled: boolean) {
	return useQuery({
		queryKey: masterChiefCapacityQueryKey,
		queryFn: async (): Promise<MasterChiefCapacity> => {
			const { data, error } = await apiClient.GET("/api/v1/masterchief/capacity");
			if (error) throw apiErrorException(error);
			return data;
		},
		enabled,
		refetchInterval: 15_000,
	});
}

export function useSetMasterChiefCapacity() {
	const queryClient = useQueryClient();
	return useMutation({
		mutationFn: async (body: MasterChiefCapacityChange) => {
			const { data, error } = await apiClient.PUT("/api/v1/masterchief/capacity", { body });
			if (error) throw apiErrorException(error);
			return data;
		},
		onSuccess: (data) => queryClient.setQueryData(masterChiefCapacityQueryKey, data),
		onError: () => void queryClient.invalidateQueries({ queryKey: masterChiefCapacityQueryKey }),
	});
}
