import { useQuery } from "@tanstack/react-query";
import { ChevronRight } from "../app-icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import type { components } from "../../../api/schema";
import { apiClient } from "../../lib/api-client";
import { apiErrorException } from "../../lib/api-error-exception";
import { aoBridge } from "../../lib/bridge";
import { useNavigateToSession } from "../../lib/navigate-to-session";
import { useUiStore } from "../../stores/ui-store";
import { AppLink } from "../AppLink";
import { formatEffortLabel } from "../settings/EffortPicker";
import { SettingsSection } from "../settings/SettingsSection";
import { Accordion, AccordionContent, AccordionItem, AccordionTrigger } from "../ui/accordion";
import { Button } from "../ui/button";
import { routingCategoryName } from "./RouteExplanation";

type Record = components["schemas"]["RoutingLogRecord"];
type Choice = components["schemas"]["RoutingLogChoice"];

export function ProjectRoutingLog({ projectId, agentLabel, routingEnabled }: {
	projectId: string;
	agentLabel: (id: string) => string;
	routingEnabled: boolean;
}) {
	const { t, i18n } = useTranslation();
	const [open, setOpen] = useState("");
	const log = useQuery({
		queryKey: ["project-routing-log", projectId],
		queryFn: async () => {
			const { data, error } = await apiClient.GET("/api/v1/projects/{id}/routing-log", {
				params: { path: { id: projectId }, query: { limit: 100 } },
			});
			if (error) throw apiErrorException(error);
			return data;
		},
	});
	const formatTime = (value: string) => new Date(value).toLocaleString(i18n.language, { dateStyle: "medium", timeStyle: "short" });
	const percent = (value: number) => new Intl.NumberFormat(i18n.language, { style: "percent", maximumFractionDigits: 1 }).format(value / 100);
	const label = (choice?: Choice) => choice
		? [agentLabel(choice.harness), choice.model, formatEffortLabel(choice.effort ?? "", t)].filter(Boolean).join(" · ")
		: t("settings.routing.log.noChoice");

	const recentWorkers = (log.data?.records ?? [])
		.filter((row) => row.source !== "reviewer" && !row.workerHost && row.mode !== "off")
		.slice(0, 10);
	const mostlyPinned = recentWorkers.filter((row) => row.reason === "manual_override" && row.pins?.length).length > recentWorkers.length / 2;

	return (
		<SettingsSection title={t("settings.routing.log.title")} description={t("settings.routing.log.description")} grouped>
			{routingEnabled && !log.error && mostlyPinned ? (
				<p className="settings-content-row text-control text-muted-foreground">{t("settings.routing.log.mostlyPinned")}</p>
			) : null}
			{log.error ? <p role="alert" className="settings-content-row text-control text-error">{log.error.message}</p>
				: log.isPending ? <p className="settings-content-row text-control text-muted-foreground">{t("settings.routing.loading")}</p>
				: !log.data?.records?.length ? <p className="settings-content-row text-control text-muted-foreground">{t("settings.routing.log.empty")}</p>
				: (
					<Accordion type="single" collapsible value={open} onValueChange={setOpen} className="divide-y divide-border">
						{log.data.records.map((row) => {
							const pick = row.chosen ?? row.launch;
							const used = (row.candidates ?? [])
								.filter((candidate) => candidate.harness === pick?.harness && candidate.model === pick.model && candidate.accountId === pick.accountId)
								.flatMap((candidate) => (candidate.windows ?? []).flatMap((window) =>
									window.freshness === "fresh" && window.usedPercent != null ? [window.usedPercent] : []));
							const source = [t(`settings.routing.log.source.${row.source}`), row.orchestratorSessionId, row.workerHost].filter(Boolean).join(" · ");
							const id = String(row.id);
							return (
								<AccordionItem key={id} value={id}>
									<AccordionTrigger className="gap-2 px-(--settings-row-inset) py-2.5 text-control focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring">
										<ChevronRight aria-hidden className="size-icon-sm shrink-0 text-muted-foreground group-data-[state=open]/row:rotate-90" />
										<span className="min-w-0 flex-1">
											<span className="block break-words text-foreground">{row.taskName || row.sessionId || t("settings.routing.log.untitled")}</span>
											<span className="block break-words text-muted-foreground">
												{[
													row.reason === "server_placement" ? t("settings.routing.log.skippedServer") : "",
													row.mode === "preview" && row.reason !== "server_placement" ? t("settings.routing.log.wouldChoose", { choice: label(row.chosen) }) : label(pick),
													row.category ? routingCategoryName(row.category, t) : "",
													used.length ? t("settings.routing.log.used", { value: percent(Math.max(...used)) }) : "",
													source,
												].filter(Boolean).join(" · ")}
											</span>
										</span>
										<time dateTime={row.at} className="shrink-0 text-xs text-muted-foreground">{formatTime(row.at)}</time>
									</AccordionTrigger>
									<AccordionContent>
										{open === id ? <RoutingLogDetail row={row} label={label} formatTime={formatTime} percent={percent} /> : null}
									</AccordionContent>
								</AccordionItem>
							);
						})}
					</Accordion>
				)}
		</SettingsSection>
	);
}

function RoutingLogDetail({ row, label, formatTime, percent }: {
	row: Record;
	label: (choice?: Choice) => string;
	formatTime: (value: string) => string;
	percent: (value: number) => string;
}) {
	const { t } = useTranslation();
	const navigateToSession = useNavigateToSession();
	const closeSettings = useUiStore((state) => state.closeSettings);
	const [copyState, setCopyState] = useState<"idle" | "copied" | "error">("idle");
	const detail = useQuery({
		queryKey: ["project-routing-log", row.projectId, row.id],
		gcTime: 0,
		queryFn: async () => {
			const { data, error } = await apiClient.GET("/api/v1/projects/{id}/routing-log/{decisionId}", {
				params: { path: { id: row.projectId, decisionId: row.id } },
			});
			if (error) throw apiErrorException(error);
			return data;
		},
	});
	const prompt = detail.data?.prompt;
	return (
		<div className="settings-content-row flex flex-col gap-3 text-control">
			<p className="break-words text-foreground">{row.detail}</p>
			<div className="flex flex-wrap gap-x-4 gap-y-1 text-muted-foreground">
				{row.categorySource ? <span>{t(`settings.routing.log.categorySource.${row.categorySource}`)}</span> : null}
				{row.selection ? <span>{t(`settings.routing.log.selection.${row.selection}`)}</span> : null}
				{row.mode === "preview" && row.launch ? <span>{t("settings.routing.log.launched", { choice: label(row.launch) })}</span> : null}
				{row.pins?.length ? <span>{t("settings.routing.log.pins", { fields: row.pins.map((pin) => t(`settings.routing.log.pin.${pin}`, { defaultValue: pin })).join(", ") })}</span> : null}
				{row.issueId ? <span>{t("settings.routing.log.issue", { id: row.issueId })}</span> : null}
				{row.sessionId ? (
					<AppLink className="text-foreground underline" href={`ao://sessions/${encodeURIComponent(row.projectId)}/${encodeURIComponent(row.sessionId)}`}
						onClick={(event) => {
							event.preventDefault();
							if (!row.sessionId) return;
							closeSettings();
							navigateToSession(row.projectId, row.sessionId);
						}}>
						{t("settings.routing.log.openSession")}
					</AppLink>
				) : null}
			</div>
			{row.candidates?.length ? (
				<ul aria-label={t("settings.routing.log.candidates")} className="divide-y divide-border">
					{row.candidates.map((candidate, index) => (
						<li key={index} className="flex flex-col gap-1 py-2">
							<p className="break-words text-foreground">{[label(candidate), candidate.accountName || candidate.accountId].filter(Boolean).join(" · ")}</p>
							<p className="break-words text-muted-foreground">
								{[
									t(`settings.routing.log.freshness.${candidate.freshness}`),
									candidate.weight != null ? t("settings.routing.log.weight", { value: candidate.weight.toFixed(3) }) : "",
									candidate.liveWorkers != null ? t("settings.routing.log.liveWorkers", { count: candidate.liveWorkers }) : "",
									candidate.skipped,
								].filter(Boolean).join(" · ")}
							</p>
							{candidate.windows?.map((window, windowIndex) => (
								<p key={windowIndex} className="break-words text-muted-foreground">
									{[
										window.label || window.id || t("settings.routing.log.window"),
										window.scope,
										window.usedPercent != null ? t("settings.routing.log.used", { value: percent(window.usedPercent) }) : "",
										t(`settings.routing.log.freshness.${window.freshness}`),
										window.resetsAt ? t("settings.routing.log.resets", { time: formatTime(window.resetsAt) }) : "",
									].filter(Boolean).join(" · ")}
								</p>
							))}
						</li>
					))}
				</ul>
			) : null}
			<div className="flex items-center justify-between gap-2">
				<h4 className="font-medium text-foreground">{t("settings.routing.log.prompt")}</h4>
				{prompt ? (
					<Button size="sm" variant="secondary" onClick={() => {
						void aoBridge.clipboard.writeText(prompt).then(() => setCopyState("copied"), () => setCopyState("error"));
					}}>
						{t(copyState === "copied" ? "settings.prompts.copied" : "settings.routing.log.copyPrompt")}
					</Button>
				) : null}
			</div>
			{copyState === "error" ? <p role="alert" className="text-error">{t("settings.routing.log.copyError")}</p> : null}
			{detail.error ? <p role="alert" className="text-error">{detail.error.message}</p>
				: detail.isPending ? <p className="text-muted-foreground">{t("settings.routing.loading")}</p>
				: prompt ? <pre tabIndex={0} aria-label={t("settings.routing.log.prompt")} className="max-h-64 overflow-auto whitespace-pre-wrap break-words text-foreground">{prompt}</pre>
				: <p className="text-muted-foreground">{t("settings.routing.log.noPrompt")}</p>}
		</div>
	);
}
