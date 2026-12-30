import type { TFunction } from "i18next";
import { useTranslation } from "react-i18next";
import type { components } from "../../../api/schema";
import { formatResetTime } from "../../lib/usage-limits";
import { formatEffortLabel } from "../settings/EffortPicker";

export type RouteDecision = components["schemas"]["RoutePreviewResult"];

const REASON_KEYS = {
	manual_override: "settings.routing.reason.manualOverride",
	unknown_explicit_category: "settings.routing.reason.unknownExplicitCategory",
	project_defaults: "settings.routing.reason.projectDefaults",
	no_eligible_choice: "settings.routing.reason.noEligibleChoice",
	approved_choice: "settings.routing.reason.approvedChoice",
	subscription_headroom: "settings.routing.reason.subscriptionHeadroom",
	balanced_choice: "settings.routing.reason.balancedChoice",
	server_placement: "settings.routing.reason.serverPlacement",
} as const satisfies Record<RouteDecision["reason"], string>;

const CATEGORY_REASON_KEYS = {
	category_selected: "settings.routing.categoryReason.selected",
	general_default: "settings.routing.categoryReason.generalDefault",
	unknown_suggestion: "settings.routing.categoryReason.unknownSuggestion",
	unconfigured_fast: "settings.routing.categoryReason.unconfiguredFast",
	unknown_explicit_category: "settings.routing.categoryReason.unknownExplicit",
} as const satisfies Record<NonNullable<RouteDecision["categoryReason"]>, string>;

const DETAIL_REASONS = new Set<RouteDecision["reason"]>(["approved_choice", "subscription_headroom", "no_eligible_choice"]);

export function routingCategoryName(id: string, t: TFunction): string {
	if (id === "fast") return t("settings.routing.category.fast");
	if (id === "general") return t("settings.routing.category.general");
	return id;
}

/** The routed agent, model and effort, or that none was picked. */
export function routePickText(decision: RouteDecision, t: TFunction, agentLabel: (harness: string) => string = (id) => id): string {
	const { candidate, effectiveEffort } = decision;
	if (!candidate) return t("settings.routing.decision.noPick");
	const pick = t("settings.routing.decision.pick", {
		agent: agentLabel(candidate.harness),
		model: candidate.model,
		effort: effectiveEffort ? formatEffortLabel(effectiveEffort, t) : t("settings.routing.modelDefaultEffort"),
	});
	const account = candidate.accountName || candidate.accountId;
	return account ? `${pick} · ${account}` : pick;
}

/** Why the decision went the way it did, in one or two sentences. */
export function routeReasonText(decision: RouteDecision, t: TFunction): string {
	const { categoryReason, category } = decision;
	const categoryText = categoryReason ? `${t(CATEGORY_REASON_KEYS[categoryReason], { category: routingCategoryName(category ?? "general", t) })} ` : "";
	return `${categoryText}${t(REASON_KEYS[decision.reason])}`;
}

/** The daemon's detail, for the reasons where it adds something. */
export function routeDetailText(decision: RouteDecision): string | undefined {
	return decision.detail && DETAIL_REASONS.has(decision.reason) ? decision.detail : undefined;
}

/**
 * What the usage readings add to the decision: that the pick is nearly empty
 * because nothing with more room is left, or, when nothing was picked because
 * every account is used up, when the first one has room again.
 */
export function routeUsageText(decision: RouteDecision, t: TFunction, locale: string, now = new Date()): string | undefined {
	const { candidate } = decision;
	if (candidate) {
		const picked = decision.candidates?.find((c) => c.harness === candidate.harness && c.model === candidate.model && (c.accountId ?? "") === (candidate.accountId ?? ""));
		return picked?.reserve ? t("settings.routing.decision.reservePick") : undefined;
	}
	const time = formatResetTime(decision.earliestResetAt, now, locale);
	return time ? t("settings.routing.decision.earliestReset", { time }) : undefined;
}

export function RouteCandidateUsage({ decision, agentLabel }: { decision: RouteDecision; agentLabel: (harness: string) => string }) {
	const { t, i18n } = useTranslation();
	if (!decision.candidates?.length) return null;
	const locale = i18n.resolvedLanguage ?? i18n.language;
	const now = new Date();
	const number = new Intl.NumberFormat(locale, { maximumSignificantDigits: 3 });
	const percent = new Intl.NumberFormat(locale, { style: "percent", maximumFractionDigits: 1 });
	return (
		<ul className="text-xs text-muted-foreground" aria-label={t("settings.routing.usage.candidates")}>
			{decision.candidates.map((candidate) => {
				const label = [agentLabel(candidate.harness), candidate.model, candidate.accountName || candidate.accountId].filter(Boolean).join(" · ");
				const usage = typeof candidate.remainingPercent !== "number"
					? t("settings.routing.usage.unknown")
					: t("settings.routing.usage.remaining", { remaining: percent.format(candidate.remainingPercent / 100), window: candidate.window });
				const resets = formatResetTime(candidate.resetsAt, now, locale);
				const notes = [
					resets ? t("settings.routing.usage.resets", { time: resets }) : "",
					candidate.planSize ? t("settings.routing.usage.planSize", { size: number.format(candidate.planSize) }) : "",
					candidate.reserve ? t("settings.routing.usage.reserve") : "",
				].filter(Boolean);
				return <li key={JSON.stringify([candidate.harness, candidate.model, candidate.accountId])}>
					{[label, usage, ...notes, t("settings.routing.usage.live", { workers: candidate.liveWorkers }), t("settings.routing.usage.weight", { weight: number.format(candidate.weight) })].join(" · ")}
				</li>;
			})}
		</ul>
	);
}

export function RouteExplanation({ decision, agentLabel = (id) => id }: { decision: RouteDecision; agentLabel?: (harness: string) => string }) {
	const { t, i18n } = useTranslation();
	const detail = routeDetailText(decision);
	const usage = routeUsageText(decision, t, i18n.resolvedLanguage ?? i18n.language);
	return (
		<div className="flex min-w-0 flex-col gap-1" data-testid="route-explanation" data-reason={decision.reason}>
			<p className="text-sm text-foreground">{routePickText(decision, t, agentLabel)}</p>
			<p className="text-control text-muted-foreground">{routeReasonText(decision, t)}</p>
			{usage ? <p className="text-pretty text-xs text-muted-foreground">{usage}</p> : null}
			{detail ? <p className="text-pretty text-xs text-passive">{detail}</p> : null}
			<RouteCandidateUsage decision={decision} agentLabel={agentLabel} />
		</div>
	);
}
