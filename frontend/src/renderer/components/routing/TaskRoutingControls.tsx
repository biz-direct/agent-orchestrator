import { useTranslation } from "react-i18next";
import { Route } from "@/components/app-icons";
import { agentLabel } from "../../lib/agent-options";
import { cn } from "../../lib/utils";
import { SettingsOptionMenu } from "../settings/SettingsOptionMenu";
import { RouteCandidateUsage, routeDetailText, routePickText, routeReasonText, routeUsageText, routingCategoryName } from "./RouteExplanation";
import type { TaskRouting } from "./useTaskRouting";

/** The Smart Routing category a new task asks for. General is the default. */
export function TaskRoutingCategoryPicker({ routing, disabled, triggerClassName }: {
	routing: TaskRouting;
	disabled?: boolean;
	triggerClassName?: string;
}) {
	const { t } = useTranslation();
	const options = [
		{ value: "", label: routingCategoryName("general", t) },
		...routing.categories.filter((id) => id !== "general").map((id) => ({ value: id, label: routingCategoryName(id, t) })),
	];
	const selected = options.find((option) => option.value === routing.category) ?? options[0];
	return (
		<SettingsOptionMenu
			aria-label={`${t("newTask.routing.category")}: ${selected.label}`}
			value={routing.category}
			options={options}
			onChange={routing.chooseCategory}
			disabled={disabled || routing.manual}
			menuAlign="start"
			menuClassName="menu-keeps-icons w-56 max-h-72"
			triggerVariant="ghost"
			triggerClassName={cn(triggerClassName, "w-fit shrink-0")}
			showCaret={false}
			renderTrigger={(option) => (
				<span className="inline-flex min-w-0 items-center gap-1.5" data-testid="task-routing-category">
					<Route aria-hidden="true" className="size-icon-sm shrink-0 text-muted-foreground" />
					<span className="min-w-0 truncate">{option?.label ?? selected.label}</span>
				</span>
			)}
		/>
	);
}

/**
 * One line on what Smart Routing will do with this task: the pick and why in
 * On, the recommendation in Preview, that a manual choice skips it, or that the
 * policy cannot be read (On then needs a manual choice to start).
 */
export function TaskRoutingNote({ routing, className }: { routing: TaskRouting; className?: string }) {
	const { t, i18n } = useTranslation();
	let text: string;
	let alert = false;
	if (routing.manual) {
		text = t("newTask.routing.manual");
	} else if (routing.error !== undefined) {
		alert = routing.mode === "on";
		text = t(routing.mode === "on" ? "newTask.routing.unreadableOn" : "newTask.routing.unreadablePreview", { error: routing.error });
	} else if (routing.pool) {
		text = t("newTask.routing.pool");
	} else if (!routing.decision) {
		text = t("newTask.routing.reading");
	} else {
		const decision = routing.decision;
		const detail = routeDetailText(decision);
		const usage = routeUsageText(decision, t, i18n.resolvedLanguage ?? i18n.language);
		const reason = [routeReasonText(decision, t), usage, detail].filter(Boolean).join(" ");
		// The daemon's refusals in On: nothing eligible, a specialty it cannot
		// honor, or a routed Unreal agent without bypassed approvals.
		const refused = routing.mode === "on" && (decision.reason === "no_eligible_choice" ||
			(Boolean(routing.category) && routing.category !== "general" && (!decision.candidate || decision.categoryReason === "unconfigured_fast")) ||
			(decision.candidate?.harness === "unreal-agent" && !routing.bypassesApprovals));
		alert = refused;
		// Fast with no choices falls back to General in the preview, but On never
		// switches a category the person named: say that instead of "General applies".
		const refusedReason = decision.candidate?.harness === "unreal-agent" && decision.reason !== "no_eligible_choice"
			? t("newTask.routing.unrealNeedsBypass")
			: decision.categoryReason === "unconfigured_fast"
				? t("newTask.routing.fastUnconfigured", { category: routingCategoryName(decision.category ?? "general", t) })
				: [reason, decision.roomInCategories?.length
					? t("newTask.routing.roomIn", { categories: decision.roomInCategories.map((id) => routingCategoryName(id, t)).join(", ") })
					: ""].filter(Boolean).join(" ");
		text = refused
			? t("newTask.routing.manualRequired", { reason: refusedReason })
			: decision.candidate
				? t(routing.mode === "on" ? "newTask.routing.on" : "newTask.routing.preview", { pick: routePickText(decision, t, agentLabel), reason })
				: t(routing.mode === "on" ? "newTask.routing.onDefaults" : "newTask.routing.previewDefaults", { reason });
		if (routing.server) text = t("newTask.routing.onServer", { server: routing.server, text });
	}
	return (
		<div className={cn("min-w-0", className)}>
			<p role={alert ? "alert" : "status"} data-testid="task-routing-note"
				className={cn("text-pretty text-xs", alert ? "text-destructive" : "text-muted-foreground")}>
				{text}
			</p>
			{!routing.manual && routing.error === undefined && routing.decision ? <RouteCandidateUsage decision={routing.decision} agentLabel={agentLabel} /> : null}
		</div>
	);
}
