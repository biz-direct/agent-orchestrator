import { useNavigate } from "@tanstack/react-router";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import { type MasterChiefBriefing as Briefing, useMasterChiefBriefing, useMasterChiefSource } from "../../hooks/useMasterChief";
import { formatRelativeTime } from "../../lib/usage-format";
import { AVAILABILITY_KEYS, CATEGORY_KEYS, FailureNotice, reasonKey, reportStateKey } from "./shared";

type NeedsYouItem = Briefing["needsYou"][number];
type BriefingProject = Briefing["projects"][number];

const REPORTS_KEYS = {
	unreadable: "masterchief.reports.unreadable",
	none: "masterchief.reports.none",
	clear: "masterchief.reports.clear",
	attention: "masterchief.reports.attention",
} as const;

const COUNT_KEYS = {
	urgent: "masterchief.count.urgent",
	decision: "masterchief.count.decision",
	informational: "masterchief.count.informational",
	background: "masterchief.count.background",
	noReport: "masterchief.count.noReport",
} as const;

export function MasterChiefBriefingView() {
	const { t, i18n } = useTranslation();
	const briefing = useMasterChiefBriefing(true);
	const page = briefing.data;
	const now = new Date();
	if (briefing.isError) {
		return (
			<div className="flex flex-col items-start gap-2">
				<FailureNotice error={briefing.error} />
				<Button onClick={() => void briefing.refetch()} size="sm" type="button" variant="secondary">{t("masterchief.retry")}</Button>
			</div>
		);
	}
	if (!page) return null;
	const nameCounts = new Map<string, number>();
	for (const project of page.projects) nameCounts.set(project.projectName, (nameCounts.get(project.projectName) ?? 0) + 1);
	const sharedName = (name: string) => (nameCounts.get(name) ?? 0) > 1;
	const byProject = new Map(page.projects.map((project) => [project.projectId, project]));
	return (
		<div className="flex flex-col gap-6">
			<div className="flex items-baseline justify-between gap-3">
				<p className="text-xs text-muted-foreground">{t("masterchief.passiveNote")}</p>
				<span className="shrink-0 text-caption text-passive">{t("masterchief.observed", { when: formatRelativeTime(page.observedAt, now, i18n.language) })}</span>
			</div>
			{page.partial ? <p role="status" className="text-sm text-foreground">{t("masterchief.partialSnapshot")}</p> : null}
			<section aria-labelledby="masterchief-needs-you" className="flex flex-col gap-2">
				<h2 id="masterchief-needs-you" className="text-subtitle font-semibold text-foreground">{t("masterchief.needsYou")}</h2>
				{page.needsYou.length === 0 ? (
					<p className="text-sm text-muted-foreground">
						{page.partial ? t("masterchief.needsYouUnknown") : t("masterchief.needsYouEmpty")}
					</p>
				) : (
					<ul className="flex flex-col divide-y divide-border rounded-lg bg-card">
						{page.needsYou.map((item) => (
							<NeedsYouRow item={item} key={`${item.projectId}/${item.sessionId}`} project={byProject.get(item.projectId)} showProjectId={sharedName(item.projectName)} />
						))}
					</ul>
				)}
			</section>
			<section aria-labelledby="masterchief-projects" className="flex flex-col gap-2">
				<h2 id="masterchief-projects" className="text-subtitle font-semibold text-foreground">{t("masterchief.projects")}</h2>
				{page.projects.length === 0 ? (
					<p className="text-sm text-muted-foreground">{t("masterchief.noProjects")}</p>
				) : (
					<ul className="flex flex-col divide-y divide-border rounded-lg bg-card">
						{page.projects.map((project) => <ProjectRow key={project.projectId} project={project} showProjectId={sharedName(project.projectName)} />)}
					</ul>
				)}
				{page.total > page.projects.length ? <p className="text-caption text-passive">{t("masterchief.partial", { shown: page.projects.length, total: page.total })}</p> : null}
			</section>
		</div>
	);
}

export function ProjectName({ name, id, showId }: { name: string; id: string; showId: boolean }) {
	const { t } = useTranslation();
	return (
		<span className="flex min-w-0 items-baseline gap-2">
			<span className="min-w-0 truncate text-control text-foreground">{name}</span>
			{showId ? <span className="shrink-0 font-mono text-caption text-passive">{t("masterchief.projectId", { id })}</span> : null}
		</span>
	);
}

function ProjectRow({ project, showProjectId }: { project: BriefingProject; showProjectId: boolean }) {
	const { t, i18n } = useTranslation();
	const counts = (Object.keys(COUNT_KEYS) as Array<keyof typeof COUNT_KEYS>).filter((key) => project.counts[key] > 0);
	return (
		<li className="flex flex-col gap-1 px-3 py-2.5">
			<div className="flex items-center justify-between gap-3">
				<ProjectName id={project.projectId} name={project.projectName} showId={showProjectId} />
				<span className="flex shrink-0 items-baseline gap-2 text-xs">
					<span className="text-foreground">{t(AVAILABILITY_KEYS[project.availability])}</span>
					{project.reason ? <span className="text-muted-foreground">{t(reasonKey(project.reason))}</span> : null}
				</span>
			</div>
			<div className="flex flex-wrap items-baseline gap-x-3 gap-y-0.5 text-xs">
				<span className="text-foreground">{t(REPORTS_KEYS[project.reports])}</span>
				{counts.map((key) => <span className="text-muted-foreground" key={key}>{t(COUNT_KEYS[key], { count: project.counts[key] })}</span>)}
				{project.latestReportAt ? <span className="text-passive">{t("masterchief.reported", { when: formatRelativeTime(project.latestReportAt, new Date(), i18n.language) })}</span> : null}
			</div>
		</li>
	);
}

function NeedsYouRow({ item, project, showProjectId }: { item: NeedsYouItem; project?: BriefingProject; showProjectId: boolean }) {
	const { t, i18n } = useTranslation();
	const navigate = useNavigate();
	const [open, setOpen] = useState(false);
	const mayWake = project?.availability === "cold";
	return (
		<li className="flex flex-col gap-1.5 px-3 py-2.5">
			<div className="flex items-baseline justify-between gap-3">
				<span className="min-w-0 truncate text-control font-medium text-foreground">{item.sessionName}</span>
				<span className="flex shrink-0 items-baseline gap-2 text-xs">
					<span className="text-foreground">{t(CATEGORY_KEYS[item.category])}</span>
					<span className="text-muted-foreground">{t(reportStateKey(item.reportState))}</span>
				</span>
			</div>
			<ProjectName id={item.projectId} name={item.projectName} showId={showProjectId} />
			{item.summary ? <p className="text-sm text-muted-foreground">{item.summary}</p> : null}
			<div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs">
				<span className="text-muted-foreground">{item.owner ? t("masterchief.owner", { name: item.owner }) : t("masterchief.ownerUnknown")}</span>
				{item.reportedAt ? <span className="text-passive">{t("masterchief.reported", { when: formatRelativeTime(item.reportedAt, new Date(), i18n.language) })}</span> : null}
				<span className="flex-1" />
				<Button aria-expanded={open} onClick={() => setOpen((value) => !value)} size="sm" type="button" variant="ghost">
					{open ? t("masterchief.hideEvidence") : t("masterchief.showEvidence")}
				</Button>
				<Button onClick={() => void navigate({ to: "/projects/$projectId", params: { projectId: item.projectId } })} size="sm" type="button" variant="secondary">
					{t("masterchief.openProject")}
				</Button>
			</div>
			{mayWake ? <p className="text-caption text-muted-foreground">{t("masterchief.mayWake")}</p> : null}
			{open ? <SourceDrawer sessionId={item.sessionId} /> : null}
		</li>
	);
}

export function SourceDrawer({ sessionId }: { sessionId: string }) {
	const { t, i18n } = useTranslation();
	const source = useMasterChiefSource(sessionId, true);
	if (source.isError) return <FailureNotice error={source.error} />;
	if (!source.data) return null;
	if (source.data.reports.length === 0) return <p className="text-xs text-muted-foreground">{t("masterchief.evidenceEmpty")}</p>;
	return (
		<ol className="flex flex-col gap-2 border-l border-border ps-3">
			{source.data.reports.map((report) => (
				<li className="flex flex-col gap-0.5" key={report.id}>
					<span className="flex items-baseline gap-2 text-xs">
						<span className="text-foreground">{t(reportStateKey(report.state))}</span>
						<span className="text-passive">{formatRelativeTime(report.createdAt, new Date(), i18n.language)}</span>
						{report.repeatCount > 1 ? <span className="text-passive">{t("masterchief.repeat", { count: report.repeatCount })}</span> : null}
					</span>
					<p className="whitespace-pre-wrap text-sm text-muted-foreground">{report.note}</p>
				</li>
			))}
		</ol>
	);
}
