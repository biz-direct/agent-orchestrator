import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect } from "react";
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
export type MasterChiefSetup = components["schemas"]["MasterChiefSetupResponse"];
export type MasterChiefSetupChange = components["schemas"]["SetMasterChiefSetupRequest"];
export type MasterChiefChair = components["schemas"]["MasterChiefChairResponse"];
export type MasterChiefRequest = components["schemas"]["MasterChiefRequest"];
export type MasterChiefIntent = components["schemas"]["MasterChiefIntent"];
export type MasterChiefWakeOffer = components["schemas"]["MasterChiefWakeOffer"];

export const masterChiefQueryKey = ["masterchief"] as const;
export const masterChiefAvailabilityQueryKey = ["masterchief", "availability"] as const;
export const masterChiefBriefingQueryKey = ["masterchief", "briefing"] as const;
export const masterChiefInboxQueryKey = ["masterchief", "inbox"] as const;
export const masterChiefCapacityQueryKey = ["masterchief", "capacity"] as const;
export const masterChiefSetupQueryKey = ["masterchief", "setup"] as const;
export const masterChiefChairQueryKey = ["masterchief", "chair"] as const;
export const masterChiefRequestsQueryKey = ["masterchief", "requests"] as const;
export const masterChiefIntentsQueryKey = ["masterchief", "intents"] as const;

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
			void queryClient.invalidateQueries({ queryKey: masterChiefRequestsQueryKey });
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

export function useMasterChiefSetup(enabled: boolean) {
	return useQuery({
		queryKey: masterChiefSetupQueryKey,
		queryFn: async (): Promise<MasterChiefSetup> => {
			const { data, error } = await apiClient.GET("/api/v1/masterchief/setup");
			if (error) throw apiErrorException(error);
			return data;
		},
		enabled,
	});
}

export function useSetMasterChiefSetup() {
	const queryClient = useQueryClient();
	return useMutation({
		mutationFn: async (body: MasterChiefSetupChange) => {
			const { data, error } = await apiClient.PUT("/api/v1/masterchief/setup", { body });
			if (error) throw apiErrorException(error);
			return data;
		},
		onSuccess: (data) => queryClient.setQueryData(masterChiefSetupQueryKey, data),
		onError: () => void queryClient.invalidateQueries({ queryKey: masterChiefSetupQueryKey }),
	});
}

export function useDecideMasterChiefGroup() {
	const queryClient = useQueryClient();
	return useMutation({
		mutationFn: async ({ proposalKey, decision }: { proposalKey: string; decision: "accept" | "reject" }) => {
			const { data, error } = await apiClient.POST("/api/v1/masterchief/setup/groups", { body: { proposalKey, decision } });
			if (error) throw apiErrorException(error);
			return data;
		},
		onSuccess: (data) => queryClient.setQueryData(masterChiefSetupQueryKey, data),
		onError: () => void queryClient.invalidateQueries({ queryKey: masterChiefSetupQueryKey }),
	});
}

export function useMasterChiefChair(enabled: boolean) {
	return useQuery({
		queryKey: masterChiefChairQueryKey,
		queryFn: async (): Promise<MasterChiefChair> => {
			const { data, error } = await apiClient.GET("/api/v1/masterchief/chair");
			if (error) throw apiErrorException(error);
			return data;
		},
		enabled,
	});
}

export function useSetMasterChiefChair() {
	const queryClient = useQueryClient();
	return useMutation({
		mutationFn: async (body: components["schemas"]["SetMasterChiefChairRequest"]) => {
			const { data, error } = await apiClient.PUT("/api/v1/masterchief/chair", { body });
			if (error) throw apiErrorException(error);
			return data;
		},
		onSuccess: (data) => queryClient.setQueryData(masterChiefChairQueryKey, data),
		onError: () => void queryClient.invalidateQueries({ queryKey: masterChiefChairQueryKey }),
	});
}

export function useCertifyMasterChiefChair() {
	const queryClient = useQueryClient();
	return useMutation({
		mutationFn: async () => {
			const { data, error } = await apiClient.POST("/api/v1/masterchief/chair/self-test");
			if (error) throw apiErrorException(error);
			return data;
		},
		onSuccess: (data) => queryClient.setQueryData(masterChiefChairQueryKey, data),
		onSettled: () => void queryClient.invalidateQueries({ queryKey: masterChiefChairQueryKey }),
	});
}

/** Polls while a request is still open, so its end and its answer show up. */
export function useMasterChiefRequests(enabled: boolean) {
	return useQuery({
		queryKey: masterChiefRequestsQueryKey,
		queryFn: async (): Promise<MasterChiefRequest[]> => {
			const { data, error } = await apiClient.GET("/api/v1/masterchief/requests", { params: { query: { limit: 50 } } });
			if (error) throw apiErrorException(error);
			return data.requests;
		},
		enabled,
		refetchInterval: (query) => (query.state.data?.some((r) => r.state === "queued" || r.state === "running") ? 2_000 : false),
	});
}

export function useAskMasterChief() {
	const queryClient = useQueryClient();
	return useMutation({
		mutationFn: async ({ clientKey, messageId }: { clientKey: string; messageId: string }) => {
			const { data, error } = await apiClient.POST("/api/v1/masterchief/requests", { body: { clientKey, messageId } });
			if (error) throw apiErrorException(error);
			return data.request;
		},
		onSettled: () => {
			void queryClient.invalidateQueries({ queryKey: masterChiefRequestsQueryKey });
			void queryClient.invalidateQueries({ queryKey: masterChiefChairQueryKey });
			void queryClient.invalidateQueries({ queryKey: masterChiefCapacityQueryKey });
		},
	});
}

export function useCancelMasterChiefRequest() {
	const queryClient = useQueryClient();
	return useMutation({
		mutationFn: async (requestId: string) => {
			const { data, error } = await apiClient.POST("/api/v1/masterchief/requests/{requestId}/cancel", { params: { path: { requestId } } });
			if (error) throw apiErrorException(error);
			return data;
		},
		onSettled: () => {
			void queryClient.invalidateQueries({ queryKey: masterChiefRequestsQueryKey });
			void queryClient.invalidateQueries({ queryKey: masterChiefCapacityQueryKey });
		},
	});
}

function inFlight(intent: MasterChiefIntent) {
	return intent.state === "confirmed" || (intent.state === "handed_off" && intent.kind === "instruct" && intent.progress !== "completed" && intent.progress !== "failed" && intent.progress !== "interrupted" && intent.progress !== "cancelled");
}

/** Polls while a handoff is under way, so accepted, started and completed show up. */
export function useMasterChiefIntents(enabled: boolean) {
	return useQuery({
		queryKey: masterChiefIntentsQueryKey,
		queryFn: async (): Promise<MasterChiefIntent[]> => {
			const { data, error } = await apiClient.GET("/api/v1/masterchief/intents", { params: { query: { limit: 50 } } });
			if (error) throw apiErrorException(error);
			return data.intents;
		},
		enabled,
		refetchInterval: (query) => (query.state.data?.some(inFlight) ? 3_000 : false),
	});
}

export function usePrepareMasterChiefInstruction() {
	return useMutation({
		mutationFn: async (body: { clientKey: string; messageId: string; projectId?: string }) => {
			const { data, error } = await apiClient.POST("/api/v1/masterchief/instructions", { body });
			if (error) throw apiErrorException(error);
			return data.intent;
		},
	});
}

export function usePrepareMasterChiefWake() {
	return useMutation({
		mutationFn: async (body: { clientKey: string; projectId: string }) => {
			const { data, error } = await apiClient.POST("/api/v1/masterchief/wakes", { body });
			if (error) throw apiErrorException(error);
			return data;
		},
	});
}

function useIntentAction(action: "confirm" | "cancel" | "reconcile") {
	const queryClient = useQueryClient();
	return useMutation({
		mutationFn: async (intent: MasterChiefIntent) => {
			const params = { path: { intentId: intent.id } };
			const result = action === "confirm"
				? await apiClient.POST("/api/v1/masterchief/intents/{intentId}/confirm", { params, body: { expectedVersion: intent.version, payloadHash: intent.payloadHash } })
				: action === "cancel"
					? await apiClient.POST("/api/v1/masterchief/intents/{intentId}/cancel", { params })
					: await apiClient.POST("/api/v1/masterchief/intents/{intentId}/reconcile", { params });
			if (result.error) throw apiErrorException(result.error);
			return result.data;
		},
		onSettled: () => {
			void queryClient.invalidateQueries({ queryKey: masterChiefIntentsQueryKey });
			void queryClient.invalidateQueries({ queryKey: masterChiefAvailabilityQueryKey });
			void queryClient.invalidateQueries({ queryKey: masterChiefBriefingQueryKey });
		},
	});
}

export const useConfirmMasterChiefIntent = () => useIntentAction("confirm");
export const useCancelMasterChiefIntent = () => useIntentAction("cancel");
export const useReconcileMasterChiefIntent = () => useIntentAction("reconcile");

let landingChecked = false;

/** Opens MasterChief once per app start when the operator chose it as the landing page. */
export function useMasterChiefLanding(open: () => void) {
	const status = useMasterChief();
	const enrolled = (status.data?.capability.version ?? 0) >= 4 && (status.data?.state === "active" || status.data?.state === "paused");
	const setup = useMasterChiefSetup(enrolled && !landingChecked);
	useEffect(() => {
		if (landingChecked || status.isPending) return;
		if (!enrolled) {
			landingChecked = true;
			return;
		}
		if (setup.isPending) return;
		landingChecked = true;
		if (setup.data?.landing === "masterchief") open();
	}, [enrolled, open, setup.data, setup.isPending, status.isPending]);
}

export type MasterChiefConsultation = components["schemas"]["MasterChiefConsultation"];

export const masterChiefConsultationsQueryKey = ["masterchief", "consultations"] as const;

/** Polls while any consultation is open, so each recipient's progress shows up. */
export function useMasterChiefConsultations(enabled: boolean) {
	return useQuery({
		queryKey: masterChiefConsultationsQueryKey,
		queryFn: async (): Promise<MasterChiefConsultation[]> => {
			const { data, error } = await apiClient.GET("/api/v1/masterchief/consultations", { params: { query: { limit: 50 } } });
			if (error) throw apiErrorException(error);
			return data.consultations;
		},
		enabled,
		refetchInterval: (query) => (query.state.data?.some((c) => c.state === "open") ? 2_000 : false),
	});
}

export function usePrepareMasterChiefConsultation() {
	return useMutation({
		mutationFn: async (body: { clientKey: string; messageId: string; projectIds?: string[] }) => {
			const { data, error } = await apiClient.POST("/api/v1/masterchief/consultations", { body });
			if (error) throw apiErrorException(error);
			return data.consultation;
		},
	});
}

function useConsultationAction(action: "confirm" | "cancel") {
	const queryClient = useQueryClient();
	return useMutation({
		mutationFn: async ({ consultation, recordedOnly }: { consultation: MasterChiefConsultation; recordedOnly?: boolean }) => {
			const params = { path: { consultationId: consultation.id } };
			const result = action === "confirm"
				? await apiClient.POST("/api/v1/masterchief/consultations/{consultationId}/confirm", {
					params, body: { expectedVersion: consultation.version, payloadHash: consultation.payloadHash, recordedOnly },
				})
				: await apiClient.POST("/api/v1/masterchief/consultations/{consultationId}/cancel", { params });
			if (result.error) throw apiErrorException(result.error);
			return result.data;
		},
		onSettled: () => {
			void queryClient.invalidateQueries({ queryKey: masterChiefConsultationsQueryKey });
			void queryClient.invalidateQueries({ queryKey: masterChiefCapacityQueryKey });
		},
	});
}

export const useConfirmMasterChiefConsultation = () => useConsultationAction("confirm");
export const useCancelMasterChiefConsultation = () => useConsultationAction("cancel");
