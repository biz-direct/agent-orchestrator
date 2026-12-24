import { type FormEvent, useState } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { type MasterChiefCapacity, useMasterChiefCapacity, useSetMasterChiefCapacity } from "../../hooks/useMasterChief";
import { FailureNotice } from "./shared";

const HOLD_KEYS = {
	concurrency_full: "masterchief.capacity.hold.concurrency_full",
	window_exhausted: "masterchief.capacity.hold.window_exhausted",
	no_enforceable_bound: "masterchief.capacity.hold.no_enforceable_bound",
	paused: "masterchief.capacity.hold.paused",
} as const;

const WORK_STATE_KEYS = {
	held: "masterchief.capacity.state.held",
	running: "masterchief.capacity.state.running",
	settled: "masterchief.capacity.state.settled",
	released: "masterchief.capacity.state.released",
	uncertain: "masterchief.capacity.state.uncertain",
} as const;

const PURPOSE_KEYS = {
	briefing_answer: "masterchief.capacity.purpose.briefing_answer",
} as const;

function purposeKey(purpose: string) {
	return Object.hasOwn(PURPOSE_KEYS, purpose) ? PURPOSE_KEYS[purpose as keyof typeof PURPOSE_KEYS] : "masterchief.capacity.purpose.other";
}

export function MasterChiefCapacityView() {
	const { t, i18n } = useTranslation();
	const capacity = useMasterChiefCapacity(true);
	const view = capacity.data;
	if (capacity.isError) {
		return (
			<div className="flex flex-col items-start gap-2">
				<FailureNotice error={capacity.error} />
				<Button onClick={() => void capacity.refetch()} size="sm" type="button" variant="secondary">{t("masterchief.retry")}</Button>
			</div>
		);
	}
	if (!view) return null;
	const time = (at: string) => new Intl.DateTimeFormat(i18n.language, { timeStyle: "short" }).format(new Date(at));
	return (
		<div className="flex flex-col gap-4">
			<p className="text-xs text-muted-foreground">{t("masterchief.capacity.note")}</p>
			<section aria-labelledby="masterchief-capacity-now" className="flex flex-col gap-1.5">
				<h2 id="masterchief-capacity-now" className="text-subtitle font-semibold text-foreground">{t("masterchief.capacity.now")}</h2>
				<p className="text-sm text-foreground" role="status">
					{view.hold
						? t(HOLD_KEYS[view.hold], { when: view.resumesAt ? time(view.resumesAt) : "" })
						: t("masterchief.capacity.open")}
				</p>
				<p className="text-xs text-muted-foreground">{t("masterchief.capacity.running", { active: view.active, max: view.limits.maxConcurrent })}</p>
				<p className="text-xs text-muted-foreground">
					{t("masterchief.capacity.window", { used: view.windowUsed, units: view.limits.windowUnits, when: time(view.windowEnd) })}
				</p>
			</section>
			{view.work.length > 0 ? (
				<section aria-labelledby="masterchief-capacity-work" className="flex flex-col gap-2">
					<h2 id="masterchief-capacity-work" className="text-subtitle font-semibold text-foreground">{t("masterchief.capacity.work")}</h2>
					<ul className="flex flex-col divide-y divide-border rounded-lg bg-card">
						{view.work.map((work) => (
							<li className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-0.5 px-3 py-2 text-xs" key={work.id}>
								<span className="text-control text-foreground">{t(purposeKey(work.purpose))}</span>
								<span className="flex items-baseline gap-2">
									<span className="text-foreground">{t(WORK_STATE_KEYS[work.state])}</span>
									<span className="text-muted-foreground">{t("masterchief.capacity.units", { units: work.units })}</span>
									<span className="text-muted-foreground">
										{work.usageKnown
											? t("masterchief.capacity.usage", { input: work.inputTokens ?? 0, output: work.outputTokens ?? 0 })
											: t("masterchief.capacity.usageUnknown")}
									</span>
									<time className="text-passive" dateTime={work.createdAt}>{time(work.createdAt)}</time>
								</span>
							</li>
						))}
					</ul>
				</section>
			) : null}
			<LimitsForm key={view.limits.version} view={view} />
		</div>
	);
}

function LimitsForm({ view }: { view: MasterChiefCapacity }) {
	const { t } = useTranslation();
	const save = useSetMasterChiefCapacity();
	const [values, setValues] = useState(() => formValues(view));
	const { bounds } = view;
	const submit = (event: FormEvent) => {
		event.preventDefault();
		const ceiling = values.spendCeilingCents.trim();
		save.mutate({
			expectedVersion: view.limits.version,
			maxConcurrent: Number(values.maxConcurrent),
			windowUnits: Number(values.windowUnits),
			windowMinutes: Number(values.windowMinutes),
			...(ceiling ? { spendCeilingCents: Number(ceiling) } : {}),
		});
	};
	const field = (name: keyof typeof values, label: string, min: number, max?: number, hint?: string) => (
		<div className="flex flex-col gap-1">
			<Label htmlFor={`masterchief-capacity-${name}`}>{label}</Label>
			<Input
				aria-describedby={hint ? `masterchief-capacity-${name}-hint` : undefined}
				id={`masterchief-capacity-${name}`}
				inputMode="numeric"
				max={max}
				min={min}
				onChange={(event) => setValues((current) => ({ ...current, [name]: event.target.value }))}
				type="number"
				value={values[name]}
			/>
			{hint ? <p className="text-xs text-muted-foreground" id={`masterchief-capacity-${name}-hint`}>{hint}</p> : null}
		</div>
	);
	return (
		<form aria-labelledby="masterchief-capacity-limits" className="flex flex-col gap-3" onSubmit={submit}>
			<h2 id="masterchief-capacity-limits" className="text-subtitle font-semibold text-foreground">{t("masterchief.capacity.limits")}</h2>
			{!view.saved ? <p className="text-xs text-muted-foreground">{t("masterchief.capacity.defaults")}</p> : null}
			<div className="grid gap-3 sm:grid-cols-3">
				{field("maxConcurrent", t("masterchief.capacity.maxConcurrent"), 1, bounds.maxConcurrent)}
				{field("windowUnits", t("masterchief.capacity.windowUnits"), 1, bounds.maxWindowUnits)}
				{field("windowMinutes", t("masterchief.capacity.windowMinutes"), bounds.minWindowMinutes, bounds.maxWindowMinutes)}
			</div>
			{field("spendCeilingCents", t("masterchief.capacity.spendCeiling"), 0, undefined, t("masterchief.capacity.spendCeilingHint"))}
			{save.isError ? <FailureNotice error={save.error} /> : null}
			<div>
				<Button loading={save.isPending} loadingLabel={t("masterchief.capacity.saving")} size="sm" type="submit" variant="secondary">
					{t("masterchief.capacity.save")}
				</Button>
			</div>
		</form>
	);
}

function formValues(view: MasterChiefCapacity) {
	return {
		maxConcurrent: String(view.limits.maxConcurrent),
		windowUnits: String(view.limits.windowUnits),
		windowMinutes: String(view.limits.windowMinutes),
		spendCeilingCents: view.limits.spendCeilingCents === undefined ? "" : String(view.limits.spendCeilingCents),
	};
}
