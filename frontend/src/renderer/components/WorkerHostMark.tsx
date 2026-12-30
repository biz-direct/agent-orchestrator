import { Server, WifiOff } from "@/components/app-icons";
import type { TFunction } from "i18next";
import { useTranslation } from "react-i18next";
import { cn } from "../lib/utils";
import type { SessionWorkerHost, WorkerPoolChoice } from "../types/workspace";
import { Tooltip, TooltipContent, TooltipTrigger } from "./ui/tooltip";

/**
 * What a remote worker's server is doing, in one short phrase: where it runs
 * while the server answers, otherwise what is wrong with the server.
 */
export function workerHostDescription(workerHost: SessionWorkerHost, t: TFunction): string {
	switch (workerHost.state) {
		case "unreachable":
			return t("workerHost.unreachable", { host: workerHost.name });
		case "needs_sign_in":
			return t("workerHost.needsSignIn", { host: workerHost.name });
		case "needs_update":
			return t("workerHost.needsUpdate", { host: workerHost.name });
		case "unknown":
			return t("workerHost.checking", { host: workerHost.name });
		default:
			return t("shell.runsOnHost", { host: workerHost.name });
	}
}

/**
 * A server state worth naming beside the server, in a word or two; none while
 * it answers. The words are Settings > Servers' own, so the two never differ.
 */
export function workerHostStateWord(workerHost: SessionWorkerHost, t: TFunction): string | undefined {
	switch (workerHost.state) {
		case "unreachable":
			return t("settings.servers.state.unreachable");
		case "needs_sign_in":
			return t("settings.servers.state.needsSignIn");
		case "needs_update":
			return t("settings.servers.state.needsUpdate");
		default:
			return undefined;
	}
}

export function workerHostCapacityText(capacity: NonNullable<SessionWorkerHost["capacity"]>, t: TFunction, locale?: string): string {
	const resources = capacity.resources;
	const number = new Intl.NumberFormat(locale, { maximumFractionDigits: 2 });
	const memory = t("settings.servers.capacity.memory", {
		free: number.format(resources.availableBytes / 1e9),
		total: number.format(resources.totalBytes / 1e9),
	});
	if (resources.load5 < 0 || resources.cpuCount <= 0) return memory;
	return `${memory} · ${t("settings.servers.capacity.load", { load: number.format(resources.load5 / resources.cpuCount) })}`;
}

/** A skipped pool server with why, in a word: "vm (full)". */
function poolSkipLabel(skip: WorkerPoolChoice["skipped"][number], t: TFunction): string {
	switch (skip.code) {
		case "WORKER_HOST_FULL":
		case "WORKER_HOST_AT_CAPACITY":
			return t("workerHost.poolChoice.skip.full", { host: skip.host });
		case "WORKER_HOST_UNREACHABLE":
			return t("workerHost.poolChoice.skip.unreachable", { host: skip.host });
		case "WORKER_HOST_NEEDS_SIGN_IN":
			return t("workerHost.poolChoice.skip.needsSignIn", { host: skip.host });
		case "WORKER_HOST_NEEDS_UPDATE":
			return t("workerHost.poolChoice.skip.needsUpdate", { host: skip.host });
		case "ROUTING_MANUAL_CHOICE_REQUIRED":
			return t("workerHost.poolChoice.skip.noChoice", { host: skip.host });
		default:
			return t("workerHost.poolChoice.skip.other", { host: skip.host });
	}
}

/**
 * Why a worker placed from a pool runs on its server: the rule that picked
 * it, the free slots it had, and the servers skipped with why.
 */
export function workerHostPoolChoiceText(choice: WorkerPoolChoice, t: TFunction, locale?: string): string {
	const params = { pool: choice.pool.join(", "), free: choice.freeSlots, limit: choice.workerLimit };
	const tied = choice.rule === "round_robin";
	const picked = choice.rule === "most_usage" ? t("workerHost.poolChoice.mostUsage", { pool: params.pool })
		: choice.headroomGB == null
		? t(tied ? "workerHost.poolChoice.roundRobin" : "workerHost.poolChoice.leastLoaded", params)
		: t(tied ? "workerHost.poolChoice.roundRobinMemory" : "workerHost.poolChoice.leastLoadedMemory", {
			pool: params.pool,
			headroom: new Intl.NumberFormat(locale, { maximumFractionDigits: 2 }).format(choice.headroomGB),
		});
	if (choice.skipped.length === 0) return picked;
	return `${picked}. ${t("workerHost.poolChoice.skipped", { servers: choice.skipped.map((skip) => poolSkipLabel(skip, t)).join(", ") })}`;
}

/** The server needs the user (sign in, update), not just time. */
function workerHostNeedsUser(workerHost: SessionWorkerHost): boolean {
	return workerHost.state === "needs_sign_in" || workerHost.state === "needs_update";
}

/**
 * Marks a remote worker with a server icon, the way CloudMark marks a Cloud
 * session: no border or fill. The server's name and health are on hover, or
 * beside the icon in the `label` form, with a bad state in a word after it
 * ("ao-worker · Unreachable"). A server that needs sign-in or an
 * update takes the review amber (a person's turn); an unreachable one is said
 * in words, while the row's status slot carries the unreachable glyph.
 */
export function WorkerHostMark({
	workerHost,
	variant = "icon",
	className,
}: {
	workerHost: SessionWorkerHost;
	/** `icon` shows the name on hover; `label` writes it beside the icon. */
	variant?: "icon" | "label";
	className?: string;
}) {
	const { t, i18n } = useTranslation();
	const description = workerHostDescription(workerHost, t);
	const poolChoice = workerHost.poolChoice ? workerHostPoolChoiceText(workerHost.poolChoice, t, i18n.resolvedLanguage) : undefined;
	const stateWord = workerHostStateWord(workerHost, t);
	const capacity = workerHost.capacity;
	const resources = capacity ? workerHostCapacityText(capacity, t, i18n.resolvedLanguage) : undefined;
	const pressure = capacity?.pressureReason ? t("settings.servers.capacity.pressure") : undefined;
	const label = [description, pressure, resources, poolChoice].filter(Boolean).join(". ");
	const tone = workerHostNeedsUser(workerHost) || pressure ? "text-status-in-review" : "text-muted-foreground";
	return (
		<Tooltip>
			<TooltipTrigger asChild>
				<span
					aria-label={label}
					className={cn(
						"inline-flex min-w-0 shrink-0 items-center gap-1",
						variant === "label" && "max-w-1/2 shrink",
						tone,
						className,
					)}
					data-worker-host={workerHost.name}
					data-worker-host-state={workerHost.state}
					role="img"
				>
					<Server aria-hidden="true" className={variant === "label" ? "size-icon-xs shrink-0" : "size-icon-sm shrink-0"} />
					{variant === "label" ? (
						<span aria-hidden="true" className="truncate">
							{stateWord ? `${workerHost.name} · ${stateWord}` : workerHost.name}
						</span>
					) : null}
				</span>
			</TooltipTrigger>
			<TooltipContent side="top">
				{resources || poolChoice ? (
					<span className="flex max-w-72 flex-col gap-0.5">
						<span>{description}</span>
						{pressure ? <span>{pressure}</span> : null}
						{resources ? <span>{resources}</span> : null}
						{poolChoice ? <span>{poolChoice}</span> : null}
					</span>
				) : description}
			</TooltipContent>
		</Tooltip>
	);
}

/**
 * The status slot of a remote worker whose server cannot be reached: a
 * crossed-out signal in place of the last reported state, which is no longer
 * known to be true.
 */
export function WorkerHostUnreachableGlyph({ className }: { className?: string }) {
	return (
		<WifiOff
			aria-hidden="true"
			className={cn("-mx-0.5 size-icon-xs shrink-0 text-muted-foreground", className)}
			data-session-unreachable=""
		/>
	);
}
