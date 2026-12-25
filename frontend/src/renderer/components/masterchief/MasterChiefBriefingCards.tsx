import { useNavigate } from "@tanstack/react-router";
import type { ComponentType } from "react";
import { useTranslation } from "react-i18next";
import { CircleHelp, CircleAlert, Settings2 } from "@/components/app-icons";
import { type MasterChiefBriefing, useMasterChiefBriefing } from "../../hooks/useMasterChief";
import { cn } from "../../lib/utils";
import { QuickDetailsCard } from "../SessionQuickDetails";
import { Button } from "../ui/button";
import { Pressable } from "../ui/pressable";
import { FailureNotice } from "./shared";

type BriefingProject = MasterChiefBriefing["projects"][number];
type BriefingWorker = MasterChiefBriefing["needsYou"][number];

const ITEM_LIMIT = 3;
const BLOCKED_STATES = new Set(["blocked", "stuck", "silent"]);
const ROW_CLASS = "group flex w-full min-w-0 items-center gap-2 rounded-md px-2 py-1.5 text-left text-sm hover:bg-interactive-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/60";

/** MasterChief's briefing: one card per chosen project, stacked under Quick Details. */
export function MasterChiefBriefingCards() {
	const { t } = useTranslation();
	const navigate = useNavigate();
	const briefing = useMasterChiefBriefing(true);
	const chooseProjects = () => void navigate({ to: "/masterchief" });
	if (briefing.isError) {
		return (
			<QuickDetailsCard label={t("masterchief.briefing.label")} testId="masterchief-briefing-error">
				<div className="flex flex-col items-start gap-2 p-3">
					<FailureNotice error={briefing.error} />
					<Button onClick={() => void briefing.refetch()} size="xs" type="button" variant="secondary">{t("masterchief.retry")}</Button>
				</div>
			</QuickDetailsCard>
		);
	}
	const page = briefing.data;
	if (!page) return null;
	return (
		<>
			{page.projects.map((project, index) => (
				<ProjectCard
					key={project.projectId}
					last={index === page.projects.length - 1}
					onChooseProjects={chooseProjects}
					project={project}
					workers={page.needsYou.filter((worker) => worker.projectId === project.projectId)}
				/>
			))}
		</>
	);
}

function ProjectCard({ project, workers, last, onChooseProjects }: {
	project: BriefingProject;
	workers: BriefingWorker[];
	last: boolean;
	onChooseProjects: () => void;
}) {
	const { t } = useTranslation();
	const navigate = useNavigate();
	const needsYou = workers.filter((worker) => worker.reportState === "needs_input");
	const blocked = workers.filter((worker) => BLOCKED_STATES.has(worker.reportState));
	const moving = project.counts.background + project.counts.noReport;
	const items = [...needsYou, ...blocked];
	const shown = items.slice(0, ITEM_LIMIT);
	const orchestrator = project.orchestrator && project.availability !== "stopped" && project.availability !== "absent" ? project.orchestrator : undefined;
	const openProject = () => void navigate({ to: "/projects/$projectId", params: { projectId: project.projectId } });
	const openSession = (sessionId: string) => void navigate({ to: "/projects/$projectId/sessions/$sessionId", params: { projectId: project.projectId, sessionId } });

	return (
		<QuickDetailsCard label={t("masterchief.briefing.projectLabel", { project: project.projectName })} testId="masterchief-briefing-card">
			<div className="flex min-w-0 flex-col select-none p-1.5">
				<div className="flex items-center justify-between gap-2">
					<Pressable className={cn(ROW_CLASS, "flex-1 font-medium text-muted-foreground hover:text-foreground")} data-quick-details-row="" onClick={openProject} title={project.projectName} type="button">
						<span className="truncate">{project.projectName}</span>
					</Pressable>
					{orchestrator ? (
						<Button className="shrink-0" onClick={() => openSession(orchestrator.sessionId)} size="xs" type="button" variant="quiet">
							{t("masterchief.briefing.orchestrator")}
						</Button>
					) : (
						<span className="shrink-0 px-2 text-xs text-passive">{t("masterchief.briefing.noOrchestrator")}</span>
					)}
				</div>
				{project.reports === "unreadable" ? (
					<p className="px-2 py-1.5 text-xs text-muted-foreground">{t("masterchief.briefing.unreadable")}</p>
				) : (
					<div className="flex flex-wrap items-center gap-x-3 gap-y-1 px-2 py-1.5 text-xs text-muted-foreground" data-quick-details-static-row="">
						<Count count={needsYou.length} icon={CircleHelp} label={t("masterchief.briefing.needsYou")} tone="text-status-in-review" />
						<Count count={blocked.length} icon={CircleAlert} label={t("masterchief.briefing.blocked")} tone="text-status-needs-you" />
						<Count count={moving} label={t("masterchief.briefing.moving")} tone="text-status-working" />
					</div>
				)}
				{shown.length > 0 ? (
					<>
						<div className="mx-2 my-1.5 border-t border-border" data-quick-details-divider="" />
						{shown.map((worker) => {
							const asks = worker.reportState === "needs_input";
							const Icon = asks ? CircleHelp : CircleAlert;
							return (
								<Pressable className={ROW_CLASS} data-quick-details-row="" key={worker.sessionId} onClick={() => openSession(worker.sessionId)} title={worker.summary || worker.sessionName} type="button">
									<Icon aria-label={asks ? t("masterchief.briefing.needsYou") : t("masterchief.briefing.blocked")} className={cn("size-icon-sm shrink-0", asks ? "text-status-in-review" : "text-status-needs-you")} />
									<span className="flex min-w-0 flex-col">
										<span className="truncate text-foreground">{worker.sessionName}</span>
										{worker.summary ? <span className="truncate text-xs text-muted-foreground">{worker.summary}</span> : null}
									</span>
								</Pressable>
							);
						})}
						{items.length > shown.length ? (
							<Pressable className={cn(ROW_CLASS, "text-xs text-muted-foreground hover:text-foreground")} data-quick-details-row="" data-muted="true" onClick={openProject} type="button">
								{t("masterchief.briefing.more", { count: items.length - shown.length })}
							</Pressable>
						) : null}
					</>
				) : null}
				{last ? (
					<>
						<div className="mx-2 my-1.5 border-t border-border" data-quick-details-divider="" />
						<Pressable className={cn(ROW_CLASS, "text-muted-foreground hover:text-foreground")} data-quick-details-row="" data-muted="true" onClick={onChooseProjects} type="button">
							<Settings2 aria-hidden="true" className="size-icon-sm shrink-0" />
							<span className="truncate">{t("masterchief.briefing.chooseProjects")}</span>
						</Pressable>
					</>
				) : null}
			</div>
		</QuickDetailsCard>
	);
}

function Count({ count, label, tone, icon: Icon }: { count: number; label: string; tone: string; icon?: ComponentType<{ className?: string; "aria-hidden"?: boolean }> }) {
	return (
		<span className="inline-flex items-center gap-1">
			{Icon ? <Icon aria-hidden className={cn("size-icon-xs shrink-0", count > 0 ? tone : "text-passive")} /> : <span aria-hidden="true" className={cn("size-1.5 shrink-0 rounded-full bg-current", count > 0 ? tone : "text-passive")} />}
			<span>{label}</span>
			<span className={cn("tabular-nums", count > 0 ? "text-foreground" : "text-muted-foreground")}>{count}</span>
		</span>
	);
}
