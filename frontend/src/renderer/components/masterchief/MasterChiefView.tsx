import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Building2 } from "@/components/app-icons";
import { Button } from "@/components/ui/button";
import { PageTopbar, PageTopbarTitle } from "../PageTopbar";
import {
	type MasterChiefAvailability,
	type MasterChiefStatus,
	useMasterChief,
	useMasterChiefAvailability,
	useSetMasterChiefActive,
} from "../../hooks/useMasterChief";
import { formatRelativeTime } from "../../lib/usage-format";
import { MasterChiefBriefingView } from "./MasterChiefBriefing";
import { MasterChiefCapacityView } from "./MasterChiefCapacity";
import { MasterChiefConversation } from "./MasterChiefConversation";
import { MasterChiefInboxView } from "./MasterChiefInbox";
import { MasterChiefSetupView } from "./MasterChiefSetup";
import { AVAILABILITY_KEYS, FailureNotice, reasonKey } from "./shared";

export function MasterChiefView() {
	const { t } = useTranslation();
	const status = useMasterChief();
	const setActive = useSetMasterChiefActive();
	const data = status.data;
	const enrolled = data?.state === "active" || data?.state === "paused";
	const triage = (data?.capability.version ?? 0) >= 2;
	const availability = useMasterChiefAvailability(enrolled && !triage);

	const toggle = (current: MasterChiefStatus) => {
		setActive.mutate({ active: current.state !== "active", expectedVersion: current.identity?.version ?? 0 });
	};
	const actions = data && enrolled ? (
		<Button
			loading={setActive.isPending}
			loadingLabel={data.state === "active" ? t("masterchief.pausing") : t("masterchief.resuming")}
			onClick={() => toggle(data)}
			size="sm"
			type="button"
			variant={data.state === "active" ? "secondary" : "primary"}
		>
			{data.state === "active" ? t("masterchief.pause") : t("masterchief.resume")}
		</Button>
	) : null;

	return (
		<div className="flex min-h-0 flex-1 flex-col bg-background">
			<PageTopbar
				actions={actions}
				lead={<PageTopbarTitle as="h1" icon={<Building2 aria-hidden="true" className="size-icon-sm" />}>{t("masterchief.title")}</PageTopbarTitle>}
			/>
			<div className="min-h-0 flex-1 overflow-y-auto">
				<div className="mx-auto flex w-full max-w-3xl flex-col gap-6 px-6 py-6">
					{status.isError ? (
						<section className="flex flex-col items-start gap-3">
							<h2 className="text-heading-sm font-semibold text-foreground">{t("masterchief.unreadable")}</h2>
							<FailureNotice error={status.error} />
							<Button onClick={() => void status.refetch()} size="sm" type="button" variant="secondary">{t("masterchief.retry")}</Button>
						</section>
					) : data === null ? (
						<p className="text-sm text-muted-foreground">{t("masterchief.unsupported")}</p>
					) : data?.state === "off" ? (
						<section className="flex flex-col items-start gap-3">
							<h2 className="text-heading-sm font-semibold text-foreground">{t("masterchief.setup.heading")}</h2>
							<p className="text-sm text-muted-foreground">{t("masterchief.setup.body")}</p>
							<ul className="flex list-disc flex-col gap-1 ps-5 text-sm text-muted-foreground">
								<li>{t("masterchief.setup.noAgent")}</li>
								<li>{t("masterchief.setup.noWake")}</li>
								<li>{t("masterchief.setup.projectsUnchanged")}</li>
							</ul>
							<Button loading={setActive.isPending} loadingLabel={t("masterchief.turningOn")} onClick={() => toggle(data)} type="button" variant="primary">
								{t("masterchief.turnOn")}
							</Button>
						</section>
					) : null}
					{setActive.isError ? <FailureNotice error={setActive.error} /> : null}
					{data && enrolled ? <EnrolledState availability={availability} status={data} triage={triage} /> : null}
				</div>
			</div>
		</div>
	);
}

function EnrolledState({ status, availability, triage }: {
	status: MasterChiefStatus;
	availability: ReturnType<typeof useMasterChiefAvailability>;
	triage: boolean;
}) {
	const { t, i18n } = useTranslation();
	const conversation = (status.capability.version ?? 0) >= 3 && Boolean(status.identity?.homeThreadId);
	const chair = (status.capability.version ?? 0) >= 4;
	const instruct = (status.capability.version ?? 0) >= 5;
	const consult = (status.capability.version ?? 0) >= 6;
	const [tab, setTab] = useState<"conversation" | "briefing" | "inbox" | "capacity" | "setup">(conversation ? "conversation" : "briefing");
	const paused = status.state === "paused";
	const now = new Date();
	const since = status.state === "active" ? status.identity?.activatedAt : status.identity?.pausedAt;
	const page: MasterChiefAvailability | undefined = availability.data;
	return (
		<>
			<p className="text-sm text-muted-foreground" aria-live="polite">
				{status.state === "active" ? t("masterchief.onSince", { when: since ? formatRelativeTime(since, now, i18n.language) : "" })
					: t("masterchief.pausedSince", { when: since ? formatRelativeTime(since, now, i18n.language) : "" })}
			</p>
			{triage ? (
				<>
					<div role="group" aria-label={t("masterchief.views")} className="flex items-center gap-1">
						{conversation ? <Button aria-pressed={tab === "conversation"} onClick={() => setTab("conversation")} size="sm" type="button" variant="ghost">{t("masterchief.tab.conversation")}</Button> : null}
						<Button aria-pressed={tab === "briefing"} onClick={() => setTab("briefing")} size="sm" type="button" variant="ghost">{t("masterchief.tab.briefing")}</Button>
						<Button aria-pressed={tab === "inbox"} onClick={() => setTab("inbox")} size="sm" type="button" variant="ghost">{t("masterchief.tab.inbox")}</Button>
						{conversation ? <Button aria-pressed={tab === "capacity"} onClick={() => setTab("capacity")} size="sm" type="button" variant="ghost">{t("masterchief.tab.capacity")}</Button> : null}
						{chair ? <Button aria-pressed={tab === "setup"} onClick={() => setTab("setup")} size="sm" type="button" variant="ghost">{t("masterchief.tab.setup")}</Button> : null}
					</div>
					{tab === "conversation" && status.identity ? <MasterChiefConversation askable={chair} consultable={consult} instructable={instruct} paused={paused} threadId={status.identity.homeThreadId} />
						: tab === "inbox" ? <MasterChiefInboxView paused={paused} />
						: tab === "capacity" ? <MasterChiefCapacityView />
						: tab === "setup" ? <MasterChiefSetupView paused={paused} />
						: <MasterChiefBriefingView />}
				</>
			) : (
			<section aria-labelledby="masterchief-projects" className="flex flex-col gap-2">
				<div className="flex items-baseline justify-between gap-3">
					<h2 id="masterchief-projects" className="text-subtitle font-semibold text-foreground">{t("masterchief.projects")}</h2>
					{page ? <span className="text-caption text-passive">{t("masterchief.observed", { when: formatRelativeTime(page.observedAt, now, i18n.language) })}</span> : null}
				</div>
				<p className="text-xs text-muted-foreground">{t("masterchief.passiveNote")}</p>
				{availability.isError ? (
					<div className="flex flex-col items-start gap-2">
						<FailureNotice error={availability.error} />
						<Button onClick={() => void availability.refetch()} size="sm" type="button" variant="secondary">{t("masterchief.retry")}</Button>
					</div>
				) : page && page.projects.length === 0 ? (
					<p className="text-sm text-muted-foreground">{t("masterchief.noProjects")}</p>
				) : page ? (
					<>
						<ul className="flex flex-col divide-y divide-border rounded-lg bg-card">
							{page.projects.map((project) => (
								<li className="flex items-center justify-between gap-3 px-3 py-2.5" key={project.projectId}>
									<span className="min-w-0 truncate text-control text-foreground" title={project.projectId}>{project.projectName}</span>
									<span className="flex shrink-0 items-baseline gap-2 text-xs">
										<span className="text-foreground">{t(AVAILABILITY_KEYS[project.availability])}</span>
										{project.reason ? <span className="text-muted-foreground">{t(reasonKey(project.reason))}</span> : null}
									</span>
								</li>
							))}
						</ul>
						{page.total > page.projects.length ? <p className="text-caption text-passive">{t("masterchief.partial", { shown: page.projects.length, total: page.total })}</p> : null}
					</>
				) : null}
			</section>
			)}
		</>
	);
}
