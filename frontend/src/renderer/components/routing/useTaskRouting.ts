import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import type { components } from "../../../api/schema";
import { apiClient } from "../../lib/api-client";
import { apiErrorException } from "../../lib/api-error-exception";
import type { RouteDecision } from "./RouteExplanation";

type PolicyState = components["schemas"]["RoutingPolicyState"];
export type SmartRoutingMode = components["schemas"]["SmartRoutingConfig"]["mode"];

/** What New Task knows about Smart Routing for the task being written. */
export type TaskRouting = {
	mode: "preview" | "on";
	/** The category asked for; "" lets the daemon use General. */
	category: string;
	chooseCategory: (category: string) => void;
	categories: string[];
	/** True once the person picks an agent, model, effort or account: routing is skipped. */
	manual: boolean;
	/** The decision a launch with no manual choice would get, once read. */
	decision?: RouteDecision;
	/** Why the policy or its preview could not be read. */
	error?: string;
	/** Whether the launch bypasses approvals; a routed Unreal agent needs it. */
	bypassesApprovals?: boolean;
	/** The server the task is placed on; the route is that server's. */
	server?: string;
	/** Placed on a pool: the route is picked on the server the pool chooses, at start. */
	pool?: boolean;
};

/**
 * Smart Routing for a new task. It applies to a project task of this
 * computer's daemon when the project's mode is Preview or On, wherever it is
 * placed, and to nothing else: a Cloud, standalone or remote-host task gets
 * undefined. `runsOn` is a server's name, "pool", or "local"/undefined.
 */
export function useTaskRouting({ projectId, mode, applies, manual, runsOn }: {
	projectId?: string;
	mode?: SmartRoutingMode;
	applies: boolean;
	manual: boolean;
	runsOn?: string;
}): TaskRouting | undefined {
	const pool = runsOn === "pool";
	const server = runsOn && runsOn !== "local" && !pool ? runsOn : undefined;
	const [category, setCategory] = useState("");
	useEffect(() => setCategory(""), [projectId]);
	const active = applies && Boolean(projectId) && (mode === "preview" || mode === "on");
	const policy = useQuery({
		queryKey: ["project-routing", projectId ?? ""],
		enabled: active,
		// A refusal from the local daemon (an unreadable policy) is final: say so now.
		retry: false,
		queryFn: async () => {
			const { data, error } = await apiClient.GET("/api/v1/projects/{id}/routing", { params: { path: { id: projectId ?? "" } } });
			if (error) throw apiErrorException(error);
			return data as PolicyState;
		},
	});
	const preview = useQuery({
		queryKey: ["project-routing-preview", projectId ?? "", "task", policy.data?.revision, category, server ?? ""],
		enabled: active && !manual && !pool && policy.isSuccess,
		// A refusal from the local daemon (an unreadable policy) is final: say so now.
		retry: false,
		queryFn: async () => {
			const { data, error } = await apiClient.GET("/api/v1/projects/{id}/routing/preview", {
				params: { path: { id: projectId ?? "" }, query: { ...(category ? { category } : {}), ...(server ? { server } : {}) } },
			});
			if (error) throw apiErrorException(error);
			return data as RouteDecision;
		},
	});
	if (!active || (mode !== "preview" && mode !== "on")) return undefined;
	const failure = policy.error ?? preview.error;
	return {
		mode,
		category,
		chooseCategory: setCategory,
		categories: policy.data?.categories.map((item) => item.id) ?? [],
		manual,
		decision: manual || pool ? undefined : preview.data,
		server,
		pool,
		// The note goes on after the error, so it ends as a sentence.
		error: failure ? failure.message.trim().replace(/([^.!?])$/, "$1.") : undefined,
	};
}
