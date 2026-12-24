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
import { apiErrorCode, apiErrorDetails, apiErrorRequestId } from "../../lib/api-client";
import { formatRelativeTime } from "../../lib/usage-format";

const DENIED_KEYS = {
	not_active: "masterchief.denied.not_active",
	paused: "masterchief.denied.paused",
	scope_denied: "masterchief.denied.scope_denied",
	channel_denied: "masterchief.denied.channel_denied",
	agent_caller: "masterchief.denied.agent_caller",
	unsupported_consultation: "masterchief.denied.unsupported_consultation",
	no_certified_model: "masterchief.denied.no_certified_model",
} as const;

const AVAILABILITY_KEYS = {
	active: "masterchief.availability.active",
	busy: "masterchief.availability.busy",
	cold: "masterchief.availability.cold",
	stopped: "masterchief.availability.stopped",
	absent: "masterchief.availability.absent",
	unsupported: "masterchief.availability.unsupported",
	uncertain: "masterchief.availability.uncertain",
} as const;

const REASON_KEYS = {
	no_orchestrator: "masterchief.reason.no_orchestrator",
	idle: "masterchief.reason.idle",
	working: "masterchief.reason.working",
	waiting_input: "masterchief.reason.waiting_input",
	hibernated: "masterchief.reason.hibernated",
	parked: "masterchief.reason.parked",
	no_live_controller: "masterchief.reason.no_live_controller",
	terminated: "masterchief.reason.terminated",
	exited: "masterchief.reason.exited",
	moved: "masterchief.reason.moved",
	start_failed: "masterchief.reason.start_failed",
	starting: "masterchief.reason.starting",
	status_checking: "masterchief.reason.status_checking",
	status_unavailable: "masterchief.reason.status_unavailable",
	terminal_mode: "masterchief.reason.terminal_mode",
	ambiguous_candidates: "masterchief.reason.ambiguous_candidates",
	no_signal: "masterchief.reason.no_signal",
	sessions_unreadable: "masterchief.reason.sessions_unreadable",
} as const;

type DeniedReason = keyof typeof DENIED_KEYS;

function isDeniedReason(reason: unknown): reason is DeniedReason {
	return typeof reason === "string" && Object.hasOwn(DENIED_KEYS, reason);
}

function reasonKey(reason: string) {
	return Object.hasOwn(REASON_KEYS, reason) ? REASON_KEYS[reason as keyof typeof REASON_KEYS] : "masterchief.reason.other";
}

/** The safe explanation of a failed MasterChief call: a refusal reason, a stale version, or neither. */
export function masterChiefFailure(error: unknown): { kind: "denied" | "conflict" | "failed"; reason?: DeniedReason; requestId?: string } {
	const envelope = error instanceof Error ? error.cause : error;
	const code = apiErrorCode(envelope);
	const requestId = apiErrorRequestId(envelope);
	if (code === "MASTERCHIEF_DENIED") {
		const reason = apiErrorDetails(envelope)?.reason;
		return { kind: "denied", reason: isDeniedReason(reason) ? reason : undefined, requestId };
	}
	if (code === "MASTERCHIEF_VERSION_CONFLICT") return { kind: "conflict", requestId };
	return { kind: "failed", requestId };
}

function FailureNotice({ error }: { error: unknown }) {
	const { t } = useTranslation();
	const failure = masterChiefFailure(error);
	const text = failure.kind === "denied"
		? (failure.reason ? t(DENIED_KEYS[failure.reason]) : t("masterchief.denied.generic"))
		: failure.kind === "conflict" ? t("masterchief.conflict") : t("masterchief.failed");
	return (
		<div role="alert" className="flex flex-col gap-0.5">
			<p className="text-sm text-foreground">{text}</p>
			{failure.requestId ? <p className="font-mono text-caption text-passive">{t("masterchief.requestId", { id: failure.requestId })}</p> : null}
		</div>
	);
}

export function MasterChiefView() {
	const { t } = useTranslation();
	const status = useMasterChief();
	const setActive = useSetMasterChiefActive();
	const data = status.data;
	const enrolled = data?.state === "active" || data?.state === "paused";
	const availability = useMasterChiefAvailability(enrolled);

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
					{data && enrolled ? <EnrolledState availability={availability} status={data} /> : null}
				</div>
			</div>
		</div>
	);
}

function EnrolledState({ status, availability }: {
	status: MasterChiefStatus;
	availability: ReturnType<typeof useMasterChiefAvailability>;
}) {
	const { t, i18n } = useTranslation();
	const now = new Date();
	const since = status.state === "active" ? status.identity?.activatedAt : status.identity?.pausedAt;
	const page: MasterChiefAvailability | undefined = availability.data;
	return (
		<>
			<p className="text-sm text-muted-foreground" aria-live="polite">
				{status.state === "active" ? t("masterchief.onSince", { when: since ? formatRelativeTime(since, now, i18n.language) : "" })
					: t("masterchief.pausedSince", { when: since ? formatRelativeTime(since, now, i18n.language) : "" })}
			</p>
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
		</>
	);
}
