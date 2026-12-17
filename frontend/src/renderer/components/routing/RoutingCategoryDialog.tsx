import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useEffect, useId, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { ArrowDown, ArrowUp, Plus, Trash2 } from "@/components/app-icons";
import type { components } from "../../../api/schema";
import { agentModelsQueryOptions } from "../../hooks/useAgentModelsQuery";
import { isConcreteModelID, newestClaudeFamilyModel } from "../../lib/agent-model-choices";
import { apiClient, apiErrorCode } from "../../lib/api-client";
import { apiErrorException } from "../../lib/api-error-exception";
import { AgentModelCombobox } from "../settings/AgentModelCombobox";
import { formatEffortLabel } from "../settings/EffortPicker";
import { SettingsOptionMenu } from "../settings/SettingsOptionMenu";
import { Button } from "../ui/button";
import { Dialog, DialogContent, DialogDescription, DialogTitle, settingsDialogBodyClass, settingsDialogContentClass, settingsDialogFooterClass, settingsDialogHeaderClass } from "../ui/dialog";
import { Input } from "../ui/input";
import { Textarea } from "../ui/textarea";
import { Tooltip, TooltipContent, TooltipTrigger } from "../ui/tooltip";
import { routingCategoryName } from "./RouteExplanation";

type RoutingChoice = components["schemas"]["RoutingChoice"];
type KeyedChoice = RoutingChoice & { key: number };
type RoutingCategory = components["schemas"]["RoutingCategory"];
type EditRequest = components["schemas"]["RoutingPolicyEditRequest"];
export type RoutingEditResult = components["schemas"]["RoutingPolicyEditResult"];
export type RoutingAgentOption = { id: string; label: string };

const CATEGORY_ID = /^[a-z0-9]+(-[a-z0-9]+)*$/;

export function RoutingCategoryDialog({ projectId, revision, category, agents, onClose, onApplied, onStale }: {
	projectId: string;
	revision: string;
	/** null adds a new project category. */
	category: RoutingCategory | null;
	agents: RoutingAgentOption[];
	onClose: () => void;
	onApplied: (result: RoutingEditResult) => void;
	onStale: () => void;
}) {
	const { t } = useTranslation();
	const fieldId = useId();
	const adding = category === null;
	const [id, setID] = useState(category?.id ?? "");
	const savedDescription = category?.description ?? "";
	const [description, setDescription] = useState(savedDescription);
	// Each row keeps a stable key so moving or removing one never hands another its picker state.
	const nextKey = useRef(0);
	const keyed = (choice: RoutingChoice): KeyedChoice => ({ ...choice, key: nextKey.current++ });
	const [choices, setChoices] = useState<KeyedChoice[]>(() => (category?.choices ?? []).map(keyed));
	const [review, setReview] = useState<{ request: EditRequest; result: RoutingEditResult } | null>(null);
	const [busy, setBusy] = useState(false);
	const [error, setError] = useState<string | null>(null);

	const invalid = adding && (!CATEGORY_ID.test(id) || id.length > 63 || id === "fast" || id === "general")
		? t("settings.routing.editor.invalidId")
		: !category?.builtIn && (!description.trim() || choices.length === 0)
			? t("settings.routing.editor.needsDescriptionAndChoice")
			: choices.some((choice) => !choice.harness || !choice.model.trim())
				? t("settings.routing.editor.incompleteChoice")
				: null;

	const send = async (request: EditRequest) => {
		setBusy(true);
		setError(null);
		try {
			const { data, error: apiError } = await apiClient.PATCH("/api/v1/projects/{id}/routing", { params: { path: { id: projectId } }, body: request });
			if (apiError) {
				if (apiErrorCode(apiError) === "ROUTING_POLICY_STALE") {
					// Back to the edit step: the next review reads the new revision.
					setReview(null);
					onStale();
				}
				throw apiErrorException(apiError);
			}
			return data as RoutingEditResult;
		} catch (caught) {
			setError(caught instanceof Error ? caught.message : t("settings.routing.editor.failed"));
			return null;
		} finally {
			setBusy(false);
		}
	};

	const requestFor = (action: EditRequest["action"]): EditRequest => {
		const base = { action, category: adding ? id : category.id, expectedRevision: revision };
		if (action === "remove") return base;
		const trimmed = choices.map((choice) => ({
			harness: choice.harness,
			model: choice.model.trim(),
			...(choice.effort ? { effort: choice.effort } : {}),
			...(choice.effort && choice.higherEffort ? { higherEffort: choice.higherEffort } : {}),
		}));
		const guidance = description.trim();
		return adding || guidance !== savedDescription.trim() ? { ...base, description: guidance, choices: trimmed } : { ...base, choices: trimmed };
	};

	const startReview = async (action: EditRequest["action"]) => {
		const request = requestFor(action);
		const result = await send({ ...request, dryRun: true });
		if (result) setReview({ request, result });
	};

	const apply = async () => {
		if (!review) return;
		const result = await send(review.request);
		if (result) onApplied(result);
	};

	const update = (index: number, next: Partial<RoutingChoice>) =>
		setChoices((current) => current.map((choice, i) => (i === index ? { ...choice, ...next } : choice)));
	const move = (index: number, by: -1 | 1) =>
		setChoices((current) => {
			const next = [...current];
			[next[index], next[index + by]] = [next[index + by], next[index]];
			return next;
		});

	const title = adding
		? t("settings.routing.editor.addTitle")
		: t("settings.routing.editor.editTitle", { category: routingCategoryName(category.id, t) });

	return (
		<Dialog open onOpenChange={(open) => { if (!open && !busy) onClose(); }}>
			<DialogContent showCloseButton={false} className={settingsDialogContentClass}>
				<div className={settingsDialogHeaderClass}>
					<DialogTitle className="text-subtitle">{review ? t("settings.routing.editor.reviewTitle") : title}</DialogTitle>
					<DialogDescription className="text-control">{review ? t("settings.routing.editor.reviewDescription") : t("settings.routing.editor.description")}</DialogDescription>
				</div>
				<div className={settingsDialogBodyClass}>
					{review ? <ReviewBody result={review.result} /> : <>
						{adding ? <div className="flex flex-col gap-1.5">
							<label htmlFor={`${fieldId}-id`} className="text-xs text-muted-foreground">{t("settings.routing.editor.id")}</label>
							<Input id={`${fieldId}-id`} className="font-mono" value={id} placeholder={t("settings.routing.editor.idPlaceholder")} autoFocus
								onChange={(event) => setID(event.target.value.toLowerCase())} />
						</div> : null}
						<div className="flex flex-col gap-1.5">
							<label htmlFor={`${fieldId}-guidance`} className="text-xs text-muted-foreground">{t("settings.routing.editor.guidance")}</label>
							<Textarea id={`${fieldId}-guidance`} rows={2} value={description}
								placeholder={t("settings.routing.editor.guidancePlaceholder")}
								onChange={(event) => setDescription(event.target.value)} />
						</div>
						<div className="flex flex-col gap-1.5">
							<span className="text-xs text-muted-foreground">{t("settings.routing.editor.choices")}</span>
							{choices.length === 0 ? <p className="text-control text-muted-foreground">
								{category?.builtIn ? t("settings.routing.editor.noChoicesBuiltIn") : t("settings.routing.editor.noChoices")}
							</p> : <ol className="settings-grouped-rows flex flex-col">
								{choices.map((choice, index) => (
									<ChoiceRow key={choice.key} index={index} count={choices.length} choice={choice} projectId={projectId} agents={agents}
										onChange={(next) => update(index, next)} onMove={(by) => move(index, by)}
										onRemove={() => setChoices((current) => current.filter((_, i) => i !== index))} />
								))}
							</ol>}
							<div>
								<Button type="button" variant="ghost" size="sm" onClick={() => setChoices((current) => [...current, keyed({ harness: agents[0]?.id ?? "", model: "" })])}>
									<Plus aria-hidden="true" className="size-icon-sm" />{t("settings.routing.editor.addChoice")}
								</Button>
							</div>
						</div>
					</>}
					{error ? <p role="alert" className="text-pretty text-control text-error">{error}</p> : null}
					{!review && invalid ? <p className="text-control text-muted-foreground">{invalid}</p> : null}
				</div>
				<div className={settingsDialogFooterClass}>
					{review ? <>
						<Button type="button" variant="secondary" disabled={busy} onClick={() => { setReview(null); setError(null); }}>{t("settings.routing.editor.back")}</Button>
						<Button type="button" variant={review.request.action === "remove" ? "destructive" : "primary"} disabled={busy || review.result.changes.length === 0} onClick={() => void apply()}>
							{review.request.action === "remove" ? t("settings.routing.editor.confirmRemove") : t("settings.routing.editor.apply")}
						</Button>
					</> : <>
						{!adding && !category.builtIn ? <Button type="button" variant="destructive-ghost" className="mr-auto" disabled={busy} onClick={() => void startReview("remove")}>
							{t("settings.routing.editor.remove")}
						</Button> : null}
						<Button type="button" variant="secondary" disabled={busy} onClick={onClose}>{t("confirm.cancel")}</Button>
						<Button type="button" variant="primary" disabled={busy || invalid !== null} onClick={() => void startReview(adding ? "add" : "update")}>
							{t("settings.routing.editor.review")}
						</Button>
					</>}
				</div>
			</DialogContent>
		</Dialog>
	);
}

function ReviewBody({ result }: { result: RoutingEditResult }) {
	const { t } = useTranslation();
	if (result.changes.length === 0) return <p className="text-control text-muted-foreground">{t("settings.routing.editor.noChange")}</p>;
	return <>
		<ul className="flex list-disc flex-col gap-1 pl-5 text-control text-foreground">
			{result.changes.map((change) => <li key={change}>{change}</li>)}
		</ul>
		{result.diff ? <pre className="max-h-64 overflow-auto rounded-md bg-muted p-3 font-mono text-xs text-foreground settings-thin-scrollbar">{result.diff}</pre> : null}
		<p className="text-xs text-muted-foreground">{t("settings.routing.editor.noCommit", { path: result.path })}</p>
	</>;
}

/**
 * The catalog model a choice should name, so the router can match it by ID.
 * Claude Code's bare family aliases ("opus", "fable") name no model the
 * router can match, so they become the newest effort-capable model of that
 * family. A variant such as "opus[1m]" is its own choice and stays as saved.
 * An empty model takes the catalog's default.
 */
export function routableChoiceModel<T extends { id: string; label: string; isDefault?: boolean; efforts?: string[] }>(harness: string, model: string, models: T[]): T | undefined {
	const named = model || models.find((entry) => entry.isDefault && isConcreteModelID(entry.id))?.id || "";
	if (!named) return undefined;
	return (harness === "claude-code" && !named.includes("[") ? newestClaudeFamilyModel(models, named) : undefined) ?? models.find((entry) => entry.id === named);
}

function ChoiceRow({ index, count, choice, projectId, agents, onChange, onMove, onRemove }: {
	index: number;
	count: number;
	choice: RoutingChoice;
	projectId: string;
	agents: RoutingAgentOption[];
	onChange: (next: Partial<RoutingChoice>) => void;
	onMove: (by: -1 | 1) => void;
	onRemove: () => void;
}) {
	const { t } = useTranslation();
	const catalog = useQuery({ ...agentModelsQueryOptions(choice.harness, projectId, undefined, true), enabled: choice.harness !== "" });
	const models = catalog.data?.models ?? [];
	// Once the catalog is read, an empty model takes the catalog's default and
	// a Claude alias its concrete model, so the row names what it shows.
	const routable = catalog.isSuccess && choice.harness ? routableChoiceModel(choice.harness, choice.model, models)?.id : undefined;
	useEffect(() => {
		if (routable && routable !== choice.model) onChange({ model: routable });
	}, [routable, choice.model, onChange]);
	const efforts = ((choice.model ? routableChoiceModel(choice.harness, choice.model, models) : undefined)?.efforts ?? []).filter((value) => value && value.toLowerCase() !== "default");
	const known = new Set(efforts);
	for (const saved of [choice.effort, choice.higherEffort]) if (saved && !known.has(saved)) efforts.push(saved);
	const effortOptions = [{ value: "", label: t("settings.routing.modelDefaultEffort") }, ...efforts.map((value) => ({ value, label: formatEffortLabel(value, t) }))];
	const agentOptions = agents.some((agent) => agent.id === choice.harness) || !choice.harness ? agents : [{ id: choice.harness, label: choice.harness }, ...agents];
	const position = t("settings.routing.editor.choiceNumber", { number: index + 1 });
	const iconAction = (label: string, icon: ReactNode, onClick: () => void, disabled = false) => (
		<Tooltip><TooltipTrigger asChild>
			<Button type="button" variant="quiet" size="icon-sm" aria-label={`${label} (${position})`} disabled={disabled} onClick={onClick}>{icon}</Button>
		</TooltipTrigger><TooltipContent>{label}</TooltipContent></Tooltip>
	);
	return (
		<li className="settings-row-bar flex-wrap gap-2" data-testid="routing-choice">
			<span className="w-5 shrink-0 text-control tabular-nums text-muted-foreground">{index + 1}</span>
			<SettingsOptionMenu aria-label={`${t("settings.routing.editor.agent")} (${position})`} value={choice.harness}
				options={agentOptions.map((agent) => ({ value: agent.id, label: agent.label }))}
				onChange={(harness) => onChange({ harness, model: "", effort: undefined, higherEffort: undefined })} />
			<AgentModelCombobox aria-label={`${t("settings.routing.editor.model")} (${position})`} value={choice.model} models={models}
				agentId={choice.harness} allowCustom customModelEntry="direct" compact refreshing={catalog.isFetching}
				// A policy choice names its model: picking the catalog's default keeps that model's ID, not "".
				preserveDefaultSelection
				emptyLabel={t("settings.routing.editor.pickModel")}
				onChange={(model) => onChange({ model, effort: undefined, higherEffort: undefined })} onCustom={(model) => onChange({ model })} />
			<SettingsOptionMenu aria-label={`${t("settings.routing.editor.effort")} (${position})`} value={choice.effort ?? ""} options={effortOptions}
				onChange={(effort) => onChange({ effort: effort || undefined, higherEffort: effort ? choice.higherEffort : undefined })} />
			<SettingsOptionMenu aria-label={`${t("settings.routing.editor.higherEffort")} (${position})`} value={choice.higherEffort ?? ""} disabled={!choice.effort}
				options={[{ value: "", label: t("settings.routing.editor.noHigherEffort") }, ...effortOptions.slice(1)]}
				onChange={(higherEffort) => onChange({ higherEffort: higherEffort || undefined })} />
			<div className="ml-auto flex items-center gap-1">
				{iconAction(t("settings.routing.editor.moveUp"), <ArrowUp aria-hidden="true" className="size-icon-sm" />, () => onMove(-1), index === 0)}
				{iconAction(t("settings.routing.editor.moveDown"), <ArrowDown aria-hidden="true" className="size-icon-sm" />, () => onMove(1), index === count - 1)}
				{iconAction(t("settings.routing.editor.removeChoice"), <Trash2 aria-hidden="true" className="size-icon-sm" />, onRemove)}
			</div>
		</li>
	);
}
