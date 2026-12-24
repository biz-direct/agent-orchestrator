import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group";
import { Textarea } from "@/components/ui/textarea";
import {
	type MasterChiefChair,
	type MasterChiefSetup,
	useCertifyMasterChiefChair,
	useDecideMasterChiefGroup,
	useMasterChiefChair,
	useMasterChiefSetup,
	useSetMasterChiefChair,
	useSetMasterChiefSetup,
} from "../../hooks/useMasterChief";
import { formatRelativeTime } from "../../lib/usage-format";
import { FailureNotice } from "./shared";

const STEPS = ["discovery", "goals", "quiet_hours", "landing", "history", "groups"] as const;

const LANDING_KEYS = {
	unchanged: "masterchief.guide.landing.unchanged",
	masterchief: "masterchief.guide.landing.masterchief",
} as const;

const GAP_KEYS = {
	sessions_unreadable: "masterchief.guide.gap.sessions_unreadable",
	reports_unreadable: "masterchief.guide.gap.reports_unreadable",
} as const;

const CERT_KEYS = {
	passed: "masterchief.chair.cert.passed",
	failed: "masterchief.chair.cert.failed",
	not_run: "masterchief.chair.cert.not_run",
	unavailable: "masterchief.chair.cert.unavailable",
} as const;
type Step = (typeof STEPS)[number];

export function MasterChiefSetupView({ paused }: { paused: boolean }) {
	const { t } = useTranslation();
	const setup = useMasterChiefSetup(true);
	const chair = useMasterChiefChair(true);
	return (
		<div className="flex flex-col gap-8">
			{setup.isError ? (
				<div className="flex flex-col items-start gap-2">
					<FailureNotice error={setup.error} />
					<Button onClick={() => void setup.refetch()} size="sm" type="button" variant="secondary">{t("masterchief.retry")}</Button>
				</div>
			) : setup.data ? (
				<SetupGuide key={setup.data.version} paused={paused} refreshing={setup.isFetching} retry={() => void setup.refetch()} view={setup.data} />
			) : null}
			{chair.isError ? <FailureNotice error={chair.error} /> : chair.data ? <ChairCard key={chair.data.version} chair={chair.data} paused={paused} /> : null}
		</div>
	);
}

function SetupGuide({ view, paused, refreshing, retry }: { view: MasterChiefSetup; paused: boolean; refreshing: boolean; retry: () => void }) {
	const { t, i18n } = useTranslation();
	const save = useSetMasterChiefSetup();
	const decide = useDecideMasterChiefGroup();
	const initial: Step = view.step === "done" ? "discovery" : view.step;
	const [step, setStep] = useState<Step>(initial);
	const [goals, setGoals] = useState(view.goals);
	const [quietStart, setQuietStart] = useState(view.quietStart ?? "");
	const [quietEnd, setQuietEnd] = useState(view.quietEnd ?? "");
	const [landing, setLanding] = useState(view.landing);
	const index = STEPS.indexOf(step);
	const persist = (next: { step?: string; skip?: boolean; complete?: boolean }) => {
		save.mutate({
			expectedVersion: view.version, goals, landing, historyScope: "active",
			...(quietStart || quietEnd ? { quietStart, quietEnd } : {}),
			...next,
		});
	};
	const go = (target: Step) => {
		setStep(target);
		persist({ step: target });
	};
	const names = new Map(view.projects.map((p) => [p.projectId, p.name]));
	const now = new Date();

	return (
		<section aria-labelledby="masterchief-guide" className="flex flex-col gap-4">
			<div className="flex flex-col gap-1">
				<h2 id="masterchief-guide" className="text-subtitle font-semibold text-foreground">{t("masterchief.guide.heading")}</h2>
				<p className="text-xs text-muted-foreground">
					{view.completedAt ? t("masterchief.guide.completed")
						: view.skippedAt ? t("masterchief.guide.skipped")
						: t("masterchief.guide.stepOf", { step: index + 1, total: STEPS.length })}
				</p>
			</div>

			{step === "discovery" ? (
				<div className="flex flex-col gap-2">
					<h3 className="text-control font-semibold text-foreground">{t("masterchief.guide.discovery")}</h3>
					<p className="text-xs text-muted-foreground">{t("masterchief.guide.discoveryNote")}</p>
					{view.projects.length === 0 ? (
						<p className="text-sm text-muted-foreground">{t("masterchief.guide.noProjects")}</p>
					) : (
						<ul className="flex flex-col divide-y divide-border rounded-lg bg-card">
							{view.projects.map((p) => (
								<li className="flex items-center justify-between gap-3 px-3 py-2" key={p.projectId}>
									<span className="min-w-0 truncate text-control text-foreground" title={p.projectId}>{p.name}</span>
									<span className="shrink-0 text-xs text-muted-foreground">
										{p.activeSessions === 0 ? t("masterchief.guide.noSessions") : t("masterchief.guide.sessions", { count: p.activeSessions })}
										{p.group ? ` · ${p.group}` : ""}
									</span>
								</li>
							))}
						</ul>
					)}
				</div>
			) : step === "goals" ? (
				<div className="flex flex-col gap-1.5">
					<Label htmlFor="masterchief-goals">{t("masterchief.guide.goals")}</Label>
					<Textarea aria-describedby="masterchief-goals-note" id="masterchief-goals" maxLength={2000} onChange={(e) => setGoals(e.target.value)} value={goals} />
					<p className="text-xs text-muted-foreground" id="masterchief-goals-note">{t("masterchief.guide.goalsNote")}</p>
				</div>
			) : step === "quiet_hours" ? (
				<div className="flex flex-col gap-2">
					<h3 className="text-control font-semibold text-foreground">{t("masterchief.guide.quietHours")}</h3>
					<p className="text-xs text-muted-foreground">{t("masterchief.guide.quietNote")}</p>
					<div className="grid gap-3 sm:grid-cols-2">
						<div className="flex flex-col gap-1">
							<Label htmlFor="masterchief-quiet-start">{t("masterchief.guide.quietStart")}</Label>
							<Input id="masterchief-quiet-start" onChange={(e) => setQuietStart(e.target.value)} type="time" value={quietStart} />
						</div>
						<div className="flex flex-col gap-1">
							<Label htmlFor="masterchief-quiet-end">{t("masterchief.guide.quietEnd")}</Label>
							<Input id="masterchief-quiet-end" onChange={(e) => setQuietEnd(e.target.value)} type="time" value={quietEnd} />
						</div>
					</div>
				</div>
			) : step === "landing" ? (
				<div className="flex flex-col gap-2">
					<h3 className="text-control font-semibold text-foreground" id="masterchief-landing">{t("masterchief.guide.landing")}</h3>
					<RadioGroup aria-labelledby="masterchief-landing" onValueChange={(v) => setLanding(v as typeof landing)} value={landing}>
						{(["unchanged", "masterchief"] as const).map((value) => (
							<label className="flex items-center gap-2.5 text-sm text-foreground" key={value}>
								<RadioGroupItem value={value} />
								{t(LANDING_KEYS[value])}
							</label>
						))}
					</RadioGroup>
				</div>
			) : step === "history" ? (
				<div className="flex flex-col gap-2">
					<h3 className="text-control font-semibold text-foreground">{t("masterchief.guide.history")}</h3>
					<p className="text-sm text-foreground">{t("masterchief.guide.historyActive")}</p>
					<p className="text-xs text-muted-foreground">{t("masterchief.guide.historyArchived")}</p>
					<p className="text-xs text-muted-foreground" aria-live="polite">
						{view.coverage.complete
							? t("masterchief.guide.coverageComplete", { covered: view.coverage.covered, total: view.coverage.projects })
							: t("masterchief.guide.coveragePartial", { covered: view.coverage.covered, total: view.coverage.projects })}
						{" · "}
						{t("masterchief.observed", { when: formatRelativeTime(view.coverage.checkedAt, now, i18n.language) })}
					</p>
					{view.coverage.incomplete.length > 0 ? (
						<>
							<ul className="flex flex-col gap-1 text-xs text-muted-foreground">
								{view.coverage.incomplete.map((gap) => (
									<li key={gap.projectId}>{t(GAP_KEYS[gap.reason as keyof typeof GAP_KEYS] ?? GAP_KEYS.sessions_unreadable, { project: names.get(gap.projectId) ?? gap.projectId })}</li>
								))}
							</ul>
							<div>
								<Button loading={refreshing} loadingLabel={t("masterchief.guide.checking")} onClick={retry} size="sm" type="button" variant="secondary">
									{t("masterchief.retry")}
								</Button>
							</div>
						</>
					) : null}
				</div>
			) : (
				<div className="flex flex-col gap-2">
					<h3 className="text-control font-semibold text-foreground">{t("masterchief.guide.groups")}</h3>
					<p className="text-xs text-muted-foreground">{t("masterchief.guide.groupsNote")}</p>
					{view.proposals.length === 0 ? <p className="text-sm text-muted-foreground">{t("masterchief.guide.noProposals")}</p> : null}
					{view.proposals.map((proposal) => (
						<div className="flex flex-col gap-2 rounded-lg bg-card px-3 py-2.5" key={proposal.key}>
							<p className="text-control text-foreground">
								{t("masterchief.guide.proposal", { name: proposal.name, projects: proposal.projectIds.map((id) => names.get(id) ?? id).join(", ") })}
							</p>
							<div className="flex gap-2">
								<Button disabled={paused || decide.isPending} onClick={() => decide.mutate({ proposalKey: proposal.key, decision: "accept" })} size="xs" type="button" variant="secondary">
									{t("masterchief.guide.accept")}
								</Button>
								<Button disabled={paused || decide.isPending} onClick={() => decide.mutate({ proposalKey: proposal.key, decision: "reject" })} size="xs" type="button" variant="ghost">
									{t("masterchief.guide.reject")}
								</Button>
							</div>
						</div>
					))}
					{view.groups.filter((g) => g.state === "accepted").map((g) => (
						<p className="text-xs text-muted-foreground" key={g.id}>
							{t("masterchief.guide.accepted", { name: g.name, projects: g.projectIds.map((id) => names.get(id) ?? id).join(", ") })}
						</p>
					))}
					{decide.isError ? <FailureNotice error={decide.error} /> : null}
				</div>
			)}

			{save.isError ? <FailureNotice error={save.error} /> : null}
			<div className="flex flex-wrap items-center gap-2">
				{index > 0 ? <Button disabled={paused || save.isPending} onClick={() => go(STEPS[index - 1])} size="sm" type="button" variant="ghost">{t("masterchief.guide.back")}</Button> : null}
				{index < STEPS.length - 1 ? (
					<Button disabled={paused} loading={save.isPending} loadingLabel={t("masterchief.guide.saving")} onClick={() => go(STEPS[index + 1])} size="sm" type="button" variant="primary">
						{t("masterchief.guide.next")}
					</Button>
				) : (
					<Button disabled={paused} loading={save.isPending} loadingLabel={t("masterchief.guide.saving")} onClick={() => persist({ complete: true })} size="sm" type="button" variant="primary">
						{t("masterchief.guide.finish")}
					</Button>
				)}
				{!view.completedAt ? (
					<Button disabled={paused || save.isPending} onClick={() => persist({ step, skip: true })} size="sm" type="button" variant="quiet">{t("masterchief.guide.skip")}</Button>
				) : null}
			</div>
		</section>
	);
}

function ChairCard({ chair, paused }: { chair: MasterChiefChair; paused: boolean }) {
	const { t, i18n } = useTranslation();
	const save = useSetMasterChiefChair();
	const certify = useCertifyMasterChiefChair();
	const [model, setModel] = useState(chair.model);
	const [consent, setConsent] = useState(chair.consented);
	const now = new Date();
	return (
		<section aria-labelledby="masterchief-chair" className="flex flex-col gap-3">
			<div className="flex flex-col gap-1">
				<h2 id="masterchief-chair" className="text-subtitle font-semibold text-foreground">{t("masterchief.chair.heading")}</h2>
				<p className="text-xs text-muted-foreground">{t("masterchief.chair.note")}</p>
			</div>
			<p className="text-sm text-foreground" aria-live="polite">
				{t(CERT_KEYS[chair.certification as keyof typeof CERT_KEYS] ?? CERT_KEYS.unavailable, { version: chair.harnessVersion ?? "" })}
				{chair.checkedAt ? ` · ${formatRelativeTime(chair.checkedAt, now, i18n.language)}` : ""}
			</p>
			{chair.certification === "failed" || chair.certification === "unavailable" ? (
				<p className="text-xs text-muted-foreground">{t("masterchief.chair.briefingStays")}</p>
			) : null}
			<div className="flex flex-col gap-1">
				<Label htmlFor="masterchief-chair-model">{t("masterchief.chair.model")}</Label>
				<Input aria-describedby="masterchief-chair-model-note" id="masterchief-chair-model" maxLength={128} onChange={(e) => setModel(e.target.value)} value={model} />
				<p className="text-xs text-muted-foreground" id="masterchief-chair-model-note">{t("masterchief.chair.modelNote")}</p>
			</div>
			<div className="flex items-start gap-2">
				<Checkbox aria-describedby="masterchief-chair-consent-note" checked={consent} id="masterchief-chair-consent" onCheckedChange={(checked) => setConsent(checked === true)} />
				<div className="flex flex-col gap-1">
					<Label htmlFor="masterchief-chair-consent">{t("masterchief.chair.consent")}</Label>
					<p className="text-xs text-muted-foreground" id="masterchief-chair-consent-note">{t("masterchief.chair.consentNote")}</p>
				</div>
			</div>
			{save.isError ? <FailureNotice error={save.error} /> : null}
			{certify.isError ? <FailureNotice error={certify.error} /> : null}
			<div className="flex flex-wrap gap-2">
				<Button disabled={paused} loading={save.isPending} loadingLabel={t("masterchief.chair.saving")} onClick={() => save.mutate({ expectedVersion: chair.version, harness: chair.harness, model, consent })} size="sm" type="button" variant="secondary">
					{t("masterchief.chair.save")}
				</Button>
				<Button disabled={paused} loading={certify.isPending} loadingLabel={t("masterchief.chair.testing")} onClick={() => certify.mutate()} size="sm" type="button" variant="ghost">
					{t("masterchief.chair.test")}
				</Button>
			</div>
		</section>
	);
}
