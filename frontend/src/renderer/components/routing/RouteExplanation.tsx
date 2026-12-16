import type { TFunction } from "i18next";
import { useTranslation } from "react-i18next";
import type { components } from "../../../api/schema";
import { formatEffortLabel } from "../settings/EffortPicker";

export type RouteDecision = components["schemas"]["RoutePreviewResult"];

const REASON_KEYS = {
	manual_override: "settings.routing.reason.manualOverride",
	unknown_explicit_category: "settings.routing.reason.unknownExplicitCategory",
	project_defaults: "settings.routing.reason.projectDefaults",
	no_eligible_choice: "settings.routing.reason.noEligibleChoice",
	approved_choice: "settings.routing.reason.approvedChoice",
	subscription_headroom: "settings.routing.reason.subscriptionHeadroom",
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

export function RouteExplanation({ decision, agentLabel = (id) => id }: { decision: RouteDecision; agentLabel?: (harness: string) => string }) {
	const { t } = useTranslation();
	const { candidate, effectiveEffort, categoryReason, category } = decision;
	const pick = candidate
		? t("settings.routing.decision.pick", {
				agent: agentLabel(candidate.harness),
				model: candidate.model,
				effort: effectiveEffort ? formatEffortLabel(effectiveEffort, t) : t("settings.routing.modelDefaultEffort"),
			})
		: t("settings.routing.decision.noPick");
	return (
		<div className="flex min-w-0 flex-col gap-1" data-testid="route-explanation" data-reason={decision.reason}>
			<p className="text-sm text-foreground">{pick}</p>
			<p className="text-control text-muted-foreground">
				{categoryReason ? `${t(CATEGORY_REASON_KEYS[categoryReason], { category: routingCategoryName(category ?? "general", t) })} ` : null}
				{t(REASON_KEYS[decision.reason])}
			</p>
			{decision.detail && DETAIL_REASONS.has(decision.reason) ? <p className="text-pretty text-xs text-passive">{decision.detail}</p> : null}
		</div>
	);
}
