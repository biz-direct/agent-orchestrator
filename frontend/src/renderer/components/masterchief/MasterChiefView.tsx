import { useNavigate } from "@tanstack/react-router";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Building2 } from "@/components/app-icons";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { PageTopbar, PageTopbarTitle } from "../PageTopbar";
import { AgentModelField } from "../settings/ProjectAgentRoleControls";
import { switchEffort, type PendingAgentSwitch } from "../chat/AgentSwitchPicker";
import { liveMasterChiefSession, type MasterChiefStatus, useMasterChief, useSetMasterChiefProjects, useStartMasterChief } from "../../hooks/useMasterChief";
import { useAgentReadinessQuery } from "../../hooks/useAgentReadinessQuery";
import { useWorkspaceQuery } from "../../hooks/useWorkspaceQuery";
import { buildRankedAgentOptions, DEFAULT_AGENT_PRIORITY_RANK, isReadyAgent } from "../../lib/agent-select-options";
import { CLOUD_PROJECT_KIND, STANDALONE_PROJECT_KIND } from "../../types/workspace";
import { FailureNotice } from "./shared";

/** MasterChief's setup: the projects it works on, and the agent it starts on. */
export function MasterChiefView() {
	const { t } = useTranslation();
	const status = useMasterChief();
	const data = status.data;
	return (
		<div className="flex min-h-0 flex-1 flex-col bg-background">
			<PageTopbar lead={<PageTopbarTitle as="h1" icon={<Building2 aria-hidden="true" className="size-icon-sm" />}>{t("masterchief.title")}</PageTopbarTitle>} />
			<div className="min-h-0 flex-1 overflow-y-auto">
				<div className="mx-auto flex w-full max-w-2xl flex-col gap-6 px-6 py-6">
					{status.isError ? (
						<section className="flex flex-col items-start gap-3">
							<h2 className="text-heading-sm font-semibold text-foreground">{t("masterchief.unreadable")}</h2>
							<FailureNotice error={status.error} />
							<Button onClick={() => void status.refetch()} size="sm" type="button" variant="secondary">{t("masterchief.retry")}</Button>
						</section>
					) : data === null ? (
						<p className="text-sm text-muted-foreground">{t("masterchief.unsupported")}</p>
					) : data ? (
						<Setup key={data.projects.join(",")} status={data} />
					) : null}
				</div>
			</div>
		</div>
	);
}

function Setup({ status }: { status: MasterChiefStatus }) {
	const { t } = useTranslation();
	const navigate = useNavigate();
	const workspaceQuery = useWorkspaceQuery({ includeCloud: false });
	const workspaces = workspaceQuery.data ?? [];
	const projects = workspaces.filter((w) => !w.hostId && !w.standaloneAgent && w.kind !== STANDALONE_PROJECT_KIND && w.kind !== CLOUD_PROJECT_KIND);
	const [chosen, setChosen] = useState<ReadonlySet<string>>(() => new Set(status.projects));
	const save = useSetMasterChiefProjects();
	const start = useStartMasterChief();
	const sessionId = workspaceQuery.data ? liveMasterChiefSession(status.sessionId, workspaceQuery.data) : status.sessionId;
	const changed = chosen.size !== status.projects.length || status.projects.some((id) => !chosen.has(id));
	const toggle = (id: string, on: boolean) => setChosen((current) => {
		const next = new Set(current);
		if (on) next.add(id);
		else next.delete(id);
		return next;
	});
	const openSession = (id: string) => void navigate({ to: "/sessions/$sessionId", params: { sessionId: id } });

	return (
		<>
			<section aria-labelledby="masterchief-projects" className="flex flex-col gap-3">
				<div className="flex flex-col gap-1">
					<h2 id="masterchief-projects" className="text-subtitle font-semibold text-foreground">{t("masterchief.setup.projects")}</h2>
					<p className="text-sm text-muted-foreground">{t("masterchief.setup.about")}</p>
				</div>
				{projects.length === 0 ? (
					<p className="text-sm text-muted-foreground">{t("masterchief.noProjects")}</p>
				) : (
					<ul className="flex flex-col divide-y divide-border rounded-lg bg-card">
						{projects.map((project) => {
							const id = `masterchief-project-${project.id}`;
							return (
								<li className="flex items-center gap-3 px-3 py-2" key={project.id}>
									<Checkbox checked={chosen.has(project.id)} id={id} onCheckedChange={(checked) => toggle(project.id, checked === true)} />
									<label className="min-w-0 flex-1 truncate text-control text-foreground" htmlFor={id} title={project.id}>{project.name}</label>
								</li>
							);
						})}
					</ul>
				)}
				<p className="text-xs text-muted-foreground">{t("masterchief.setup.limit")}</p>
			</section>
			{sessionId ? (
				<div className="flex flex-col items-start gap-3">
					{save.isError ? <FailureNotice error={save.error} /> : null}
					<div className="flex flex-wrap gap-2">
						<Button disabled={!changed || chosen.size === 0} loading={save.isPending} loadingLabel={t("masterchief.setup.saving")} onClick={() => save.mutate([...chosen])} size="sm" type="button" variant="primary">
							{t("masterchief.setup.save")}
						</Button>
						<Button onClick={() => openSession(sessionId)} size="sm" type="button" variant="secondary">{t("masterchief.setup.open")}</Button>
					</div>
				</div>
			) : (
				<StartAgent
					disabled={chosen.size === 0}
					error={start.isError ? start.error : undefined}
					pending={start.isPending}
					onStart={(agent) => start.mutate({ ...agent, projects: [...chosen] }, { onSuccess: (next) => { if (next.sessionId) openSession(next.sessionId); } })}
				/>
			)}
		</>
	);
}

function StartAgent({ disabled, pending, error, onStart }: {
	disabled: boolean;
	pending: boolean;
	error?: unknown;
	onStart: (agent: { harness: string; model?: string; effort?: string; mode?: string }) => void;
}) {
	const { t } = useTranslation();
	const harnesses = useAgentReadinessQuery().data?.agents ?? [];
	const agents = buildRankedAgentOptions({ agents: harnesses, priorityRank: DEFAULT_AGENT_PRIORITY_RANK, fallbackAgents: [] })
		.filter(isReadyAgent)
		.map(({ id, label }) => ({ id, label }));
	const [harness, setHarness] = useState("");
	const [model, setModel] = useState("");
	const [effort, setEffort] = useState("");
	const [mode, setMode] = useState("");
	const [valid, setValid] = useState(true);
	const agent = harness || agents[0]?.id || "";
	const switchAgent = (next: PendingAgentSwitch | undefined) => {
		if (!next) return;
		setHarness(next.harness);
		setModel(next.model ?? "");
		setMode("");
		setEffort(switchEffort(next) ?? "");
		setValid(true);
	};
	return (
		<section aria-labelledby="masterchief-agent" className="flex flex-col items-start gap-3">
			<div className="flex flex-col gap-1">
				<h2 id="masterchief-agent" className="text-subtitle font-semibold text-foreground">{t("masterchief.setup.agent")}</h2>
				<p className="text-sm text-muted-foreground">{t("masterchief.setup.agentNote")}</p>
			</div>
			{agent ? (
				<div className="-ms-2 flex min-w-0 items-center">
					<AgentModelField
						agentId={agent}
						agentSwitch={{ projectId: "", agents, disabled: pending, onPendingChange: switchAgent }}
						effort={effort}
						key={agent}
						mode={mode}
						model={model}
						onEffortChange={setEffort}
						onModeChange={setMode}
						onModelChange={setModel}
						onValidityChange={setValid}
						projectId=""
						role="worker"
						variant="task"
					/>
				</div>
			) : (
				<p className="text-sm text-muted-foreground">{t("masterchief.setup.noAgent")}</p>
			)}
			{error ? <FailureNotice error={error} /> : null}
			<Button disabled={disabled || !agent || !valid} loading={pending} loadingLabel={t("masterchief.setup.starting")} onClick={() => onStart({ harness: agent, model: model || undefined, effort: effort || undefined, mode: mode || undefined })} type="button" variant="primary">
				{t("masterchief.setup.start")}
			</Button>
		</section>
	);
}
