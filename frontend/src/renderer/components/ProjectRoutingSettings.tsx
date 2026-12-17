import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import type { TFunction } from "i18next";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Plus } from "@/components/app-icons";
import type { components } from "../../api/schema";
import { useAgentReadinessQuery } from "../hooks/useAgentReadinessQuery";
import { isLaunchableAgent } from "../lib/agent-select-options";
import { apiClient } from "../lib/api-client";
import { workspaceQueryKey } from "../hooks/useWorkspaceQuery";
import { apiErrorException } from "../lib/api-error-exception";
import { formatEffortLabel } from "./settings/EffortPicker";
import { SettingsOptionMenu } from "./settings/SettingsOptionMenu";
import { SettingsRow } from "./settings/SettingsRow";
import { SettingsSection } from "./settings/SettingsSection";
import { ProjectRoutingLog } from "./routing/ProjectRoutingLog";
import { RouteExplanation, routingCategoryName, type RouteDecision } from "./routing/RouteExplanation";
import { RoutingCategoryDialog, type RoutingAgentOption, type RoutingEditResult } from "./routing/RoutingCategoryDialog";
import { Button } from "./ui/button";

type PolicyState = components["schemas"]["RoutingPolicyState"];
type RoutingCategory = components["schemas"]["RoutingCategory"];
export type SmartRoutingMode = "off" | "preview" | "on";

const routingQueryKey = (projectId: string) => ["project-routing", projectId] as const;
const previewQueryKey = (projectId: string) => ["project-routing-preview", projectId] as const;

type Project = components["schemas"]["Project"];

/** Smart Routing for one local project: its Off/Preview/On mode, categories and route preview. */
export function ProjectRoutingSettings({ projectId }: { projectId: string }) {
	const { t } = useTranslation();
	const queryClient = useQueryClient();
	const [editing, setEditing] = useState<RoutingCategory | null | undefined>(undefined);
	const [applied, setApplied] = useState<RoutingEditResult | null>(null);
	const policy = useQuery({
		queryKey: routingQueryKey(projectId),
		queryFn: async () => {
			const { data, error } = await apiClient.GET("/api/v1/projects/{id}/routing", { params: { path: { id: projectId } } });
			if (error) throw apiErrorException(error);
			return data as PolicyState;
		},
	});
	const readiness = useAgentReadinessQuery(true);
	const allAgents = readiness.data?.agents ?? [];
	const agents: RoutingAgentOption[] = allAgents.filter(isLaunchableAgent).map((agent) => ({ id: agent.id, label: agent.label }));
	const agentLabel = (id: string) => allAgents.find((agent) => agent.id === id)?.label ?? id;
	const refresh = () => {
		void queryClient.invalidateQueries({ queryKey: routingQueryKey(projectId) });
		void queryClient.invalidateQueries({ queryKey: previewQueryKey(projectId) });
	};

	const loadProject = async () => {
		const { data, error } = await apiClient.GET("/api/v1/projects/{id}", { params: { path: { id: projectId } } });
		if (error) throw apiErrorException(error);
		if (data?.status !== "ok" || !data.project) throw new Error(t("settings.project.degraded"));
		return data.project as Project;
	};
	const project = useQuery({ queryKey: ["project", projectId], queryFn: loadProject });
	const mode: SmartRoutingMode = project.data?.config?.smartRouting?.mode ?? "off";
	const saveMode = useMutation({
		mutationFn: async (next: SmartRoutingMode) => {
			// Re-read before the whole-config PUT so this cannot erase changes made elsewhere.
			const current = await loadProject();
			const { error } = await apiClient.PUT("/api/v1/projects/{id}/config", {
				params: { path: { id: projectId } },
				body: { config: { ...current.config, smartRouting: { mode: next } } },
			});
			if (error) throw apiErrorException(error);
		},
		onSettled: () => {
			void queryClient.invalidateQueries({ queryKey: ["project", projectId] });
			void queryClient.invalidateQueries({ queryKey: workspaceQueryKey });
		},
	});

	const modeError = saveMode.error ?? project.error;
	const modeOptions: { value: SmartRoutingMode; label: string }[] = [
		{ value: "off", label: t("settings.routing.mode.off") },
		{ value: "preview", label: t("settings.routing.mode.preview") },
		{ value: "on", label: t("settings.routing.mode.on") },
	];

	return (
		<div className="flex flex-col gap-(--size-settings-section-gap)" data-testid="project-routing-settings">
			<SettingsSection title={t("settings.routing.title")} titleHidden grouped>
				<SettingsRow label={t("settings.routing.mode.label")} description={t(`settings.routing.mode.${saveMode.isPending ? saveMode.variables : mode}Description`)}>
					<SettingsOptionMenu aria-label={t("settings.routing.mode.label")} value={saveMode.isPending ? saveMode.variables : mode} options={modeOptions}
						disabled={!project.data || saveMode.isPending} onChange={(next) => { if (next !== mode) saveMode.mutate(next); }} />
				</SettingsRow>
				{modeError ? <p role="alert" className="settings-content-row text-sm text-error">{modeError.message || t("settings.project.loadFailed")}</p> : null}
			</SettingsSection>

			<SettingsSection title={t("settings.routing.categories")} grouped
				description={policy.data ? (policy.data.exists ? t("settings.routing.fileExists", { path: policy.data.path }) : t("settings.routing.fileMissing", { path: policy.data.path })) : undefined}
				action={<Button type="button" variant="ghost" size="sm" disabled={!policy.data} onClick={() => { setApplied(null); setEditing(null); }}>
					<Plus aria-hidden="true" className="size-icon-sm" />{t("settings.routing.addCategory")}
				</Button>}>
				{policy.isPending ? <p className="settings-content-row text-control text-muted-foreground">{t("settings.routing.loading")}</p>
					: policy.error ? <div className="settings-content-row flex items-center justify-between gap-3">
						<p role="alert" className="text-pretty text-control text-error">{policy.error.message}</p>
						<Button type="button" variant="quiet" size="sm" onClick={() => void policy.refetch()}>{t("settings.project.retry")}</Button>
					</div>
					: policy.data.categories.map((category) => (
						<SettingsRow key={category.id} data-testid="routing-category" data-category={category.id}
							label={routingCategoryName(category.id, t)} description={category.description}>
							<div className="flex min-w-0 items-center gap-2">
								<span className="min-w-0 truncate text-control text-muted-foreground" title={choiceSummary(category, agentLabel, t)}>{choiceSummary(category, agentLabel, t)}</span>
								<Button type="button" variant="quiet" size="sm" aria-label={t("settings.routing.editCategory", { category: routingCategoryName(category.id, t) })}
									onClick={() => { setApplied(null); setEditing(category); }}>{t("settings.routing.edit")}</Button>
							</div>
						</SettingsRow>
					))}
			</SettingsSection>
			{applied ? <p role="status" className="-mt-2 px-(--settings-row-inset) text-pretty text-control text-muted-foreground">
				{t("settings.routing.applied", { path: applied.path })}
				{applied.warning ? <span className="block text-warning">{applied.warning}</span> : null}
			</p> : null}

			{policy.data ? <RoutePreview projectId={projectId} categories={policy.data.categories} revision={policy.data.revision} agentLabel={agentLabel} /> : null}

			<ProjectRoutingLog key={projectId} projectId={projectId} agentLabel={agentLabel} routingEnabled={mode !== "off"} />

			{editing !== undefined && policy.data ? <RoutingCategoryDialog projectId={projectId} revision={policy.data.revision} category={editing} agents={agents}
				onClose={() => setEditing(undefined)} onStale={refresh}
				onApplied={(result) => { setEditing(undefined); setApplied(result); refresh(); }} /> : null}
		</div>
	);
}

function choiceSummary(category: RoutingCategory, agentLabel: (id: string) => string, t: TFunction): string {
	if (category.choices.length === 0) return category.id === "fast" ? t("settings.routing.usesGeneral") : t("settings.routing.workerDefaults");
	return category.choices
		.map((choice) => [agentLabel(choice.harness), choice.model, choice.effort ? formatEffortLabel(choice.effort, t) : ""].filter(Boolean).join(" · "))
		.join(", ");
}

function RoutePreview({ projectId, categories, revision, agentLabel }: {
	projectId: string;
	categories: RoutingCategory[];
	revision: string;
	agentLabel: (id: string) => string;
}) {
	const { t } = useTranslation();
	const [category, setCategory] = useState("general");
	const [effortHint, setEffortHint] = useState<"normal" | "higher">("normal");
	const selected = categories.some((item) => item.id === category) ? category : "general";
	const preview = useQuery({
		queryKey: [...previewQueryKey(projectId), revision, selected, effortHint],
		queryFn: async () => {
			const { data, error } = await apiClient.GET("/api/v1/projects/{id}/routing/preview", {
				params: { path: { id: projectId }, query: { category: selected, effortHint } },
			});
			if (error) throw apiErrorException(error);
			return data as RouteDecision;
		},
	});
	return (
		<SettingsSection title={t("settings.routing.preview")} grouped description={t("settings.routing.previewDescription")}>
			<SettingsRow label={t("settings.routing.previewCategory")}>
				<SettingsOptionMenu aria-label={t("settings.routing.previewCategory")} value={selected}
					options={categories.map((item) => ({ value: item.id, label: routingCategoryName(item.id, t) }))} onChange={setCategory} />
			</SettingsRow>
			<SettingsRow label={t("settings.routing.previewEffort")}>
				<SettingsOptionMenu aria-label={t("settings.routing.previewEffort")} value={effortHint}
					options={[{ value: "normal", label: t("settings.routing.effortHint.normal") }, { value: "higher", label: t("settings.routing.effortHint.higher") }]}
					onChange={setEffortHint} />
			</SettingsRow>
			<div className="settings-content-row" aria-live="polite">
				{preview.data ? <RouteExplanation decision={preview.data} agentLabel={agentLabel} />
					: preview.error ? <p role="alert" className="text-pretty text-control text-error">{preview.error.message}</p>
						: <p className="text-control text-muted-foreground">{t("settings.routing.loading")}</p>}
			</div>
		</SettingsSection>
	);
}
