import { Laptop, Layers, Server } from "@/components/app-icons";
import { ProjectSettingsSection } from "@aoagents/product-ui";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import type { TFunction } from "i18next";
import { useEffect } from "react";
import { useTranslation } from "react-i18next";
import type { components } from "../../api/schema";
import { apiClient } from "../lib/api-client";
import { apiErrorException } from "../lib/api-error-exception";
import { isMacPlatform } from "../lib/platform";
import { cn } from "../lib/utils";
import { serverStateDetail, serverStateLabel, useServersQuery, type WorkerHost } from "./settings/ServersSection";
import { SettingsOptionMenu, type SettingsOption } from "./settings/SettingsOptionMenu";
import { SettingsRow } from "./settings/SettingsRow";
import { SettingsSection } from "./settings/SettingsSection";
import { Switch } from "./ui/switch";

/**
 * Fork: where development work runs, this computer or a server (spec #78,
 * issue #93). The daemon decides (`/api/v1/worker-placement`); these controls
 * read and set its choices, and never appear while no server is registered.
 */

type WorkerPlacementView = components["schemas"]["WorkerPlacementView"];
type SpawnPlacement = components["schemas"]["SpawnPlacement"];
type PlacementReason = SpawnPlacement["reason"];

/** The placement keyword for this computer. */
export const RUNS_ON_LOCAL = "local";
/** A project's keyword for following the global choice. */
export const RUNS_ON_DEFAULT = "default";
/** The keyword for the least-loaded server of a pool. */
export const RUNS_ON_POOL = "pool";

/** A placement choice as the daemon saves it. */
type PlacementChoice = { runsOn: string; pool?: string[] };

export const workerPlacementQueryKey = ["worker-placement"] as const;
const resolveQueryKey = ["worker-placement", "resolve"] as const;

/** The global and per-project placement choices. */
export function useWorkerPlacementSettings(enabled = true) {
	return useQuery({
		queryKey: workerPlacementQueryKey,
		enabled,
		queryFn: async (): Promise<WorkerPlacementView> => {
			const { data, error } = await apiClient.GET("/api/v1/worker-placement");
			if (error || !data) throw apiErrorException(error);
			return data;
		},
	});
}

export type ResolveInput = {
	projectId: string;
	attachments?: boolean;
	account?: boolean;
	pipeline?: boolean;
};

/** Where a task described by `input` would run when no one overrides it. */
export function useResolvedPlacement(input: ResolveInput | undefined) {
	return useQuery({
		queryKey: [...resolveQueryKey, input?.projectId, Boolean(input?.attachments), Boolean(input?.account), Boolean(input?.pipeline)],
		enabled: Boolean(input?.projectId),
		staleTime: 5_000,
		queryFn: async (): Promise<SpawnPlacement> => {
			const { data, error } = await apiClient.GET("/api/v1/worker-placement/resolve", {
				params: {
					query: {
						projectId: input?.projectId,
						...(input?.attachments ? { attachments: true } : {}),
						...(input?.account ? { account: true } : {}),
						...(input?.pipeline ? { pipeline: true } : {}),
					},
				},
			});
			if (error || !data) throw apiErrorException(error);
			return data;
		},
	});
}

/** "This Mac" on a Mac, "This computer" elsewhere. */
export function thisComputerLabel(t: TFunction): string {
	return isMacPlatform() ? t("workerPlacement.thisMac") : t("workerPlacement.thisComputer");
}

/** A server that takes no new work: unreachable, or needing sign-in or an update. */
export function serverTakesNoWork(host: WorkerHost): boolean {
	return host.state === "unreachable" || host.state === "needs_sign_in" || host.state === "needs_update";
}

/**
 * Why a task with this placement reason can never run on a server, or
 * undefined when a server may take it.
 */
export function localOnlyReason(reason: PlacementReason | undefined, t: TFunction): string | undefined {
	switch (reason) {
		case "attachments":
			return t("workerPlacement.localOnly.attachments");
		case "account":
			return t("workerPlacement.localOnly.account");
		case "pipeline":
			return t("workerPlacement.localOnly.pipeline");
		case "no_origin":
			return t("workerPlacement.localOnly.noOrigin");
		case "workspace":
			return t("workerPlacement.localOnly.workspace");
		case "requested_output":
			return t("workerPlacement.localOnly.document");
		case "session_kind":
		case "standalone":
			return t("workerPlacement.localOnly.projectTasks");
		default:
			return undefined;
	}
}

/** A server's name, with its state word when it takes no new work ("vm · Unreachable"). */
function serverOptionLabel(host: WorkerHost, t: TFunction): string {
	return serverTakesNoWork(host) ? `${host.name} · ${serverStateLabel(host.state, t)}` : host.name;
}

/**
 * This computer first, then, with `pool`, the pool of servers, then each
 * server. Servers are disabled when the session cannot leave this computer
 * (`localOnly`, which heads them) or, with `disableUnavailable`, when the
 * server takes no new work (the pool when none of its servers does).
 */
export function placementOptions(hosts: WorkerHost[], t: TFunction, { localOnly, disableUnavailable, pool }: { localOnly?: string; disableUnavailable?: boolean; pool?: boolean } = {}): SettingsOption<string>[] {
	const group = localOnly ?? t("workerPlacement.servers");
	return [
		{ value: RUNS_ON_LOCAL, label: thisComputerLabel(t), icon: <Laptop aria-hidden="true" className="size-icon-sm shrink-0" /> },
		...(pool
			? [{
				value: RUNS_ON_POOL,
				label: t("workerPlacement.pool"),
				icon: <Layers aria-hidden="true" className="size-icon-sm shrink-0" />,
				group,
				disabled: Boolean(localOnly) || (disableUnavailable && hosts.every(serverTakesNoWork)),
			}]
			: []),
		...hosts.map((host) => ({
			value: host.name,
			label: serverOptionLabel(host, t),
			icon: <Server aria-hidden="true" className="size-icon-sm shrink-0" />,
			group,
			disabled: Boolean(localOnly) || (disableUnavailable && serverTakesNoWork(host)),
		})),
	];
}

/** What a chosen server that takes no new work needs, in its own words. */
function chosenServerNote(hosts: WorkerHost[], runsOn: string | undefined, t: TFunction): string | undefined {
	const host = hosts.find((candidate) => candidate.name === runsOn);
	if (!host || !serverTakesNoWork(host)) return undefined;
	return t("workerPlacement.serverUnavailable", { name: host.name, state: serverStateLabel(host.state, t), detail: serverStateDetail(host, t) ?? "" }).trim();
}

/** What a pool whose servers all take no new work needs said, or how a pool picks. */
function poolNote(hosts: WorkerHost[], pool: string[], t: TFunction): string {
	const members = hosts.filter((host) => pool.includes(host.name));
	return members.length > 0 && members.every(serverTakesNoWork) ? t("workerPlacement.poolUnavailable") : t("workerPlacement.poolNote");
}

/** "Pool: vm, big", for a choice that follows a pool. */
function poolLabel(pool: string[] | undefined, t: TFunction): string {
	return t("workerPlacement.poolOf", { servers: (pool ?? []).join(", ") });
}

/** The pool a choice of the pool starts with: the saved one, else every server. */
function startingPool(saved: string[] | undefined, hosts: WorkerHost[]): string[] {
	return saved && saved.length > 0 ? saved : hosts.map((host) => host.name).sort();
}

/** Saves a placement choice and refreshes everything decided from it. */
function useSavePlacement(path: "default" | { projectId: string }) {
	const queryClient = useQueryClient();
	return useMutation({
		mutationFn: async (choice: PlacementChoice) => {
			const body = choice.runsOn === RUNS_ON_POOL ? { runsOn: choice.runsOn, pool: choice.pool } : { runsOn: choice.runsOn };
			const { data, error } = path === "default"
				? await apiClient.PUT("/api/v1/worker-placement/default", { body })
				: await apiClient.PUT("/api/v1/worker-placement/projects/{projectId}", { params: { path: { projectId: path.projectId } }, body });
			if (error || !data) throw apiErrorException(error);
			return data;
		},
		onSuccess: (view) => {
			queryClient.setQueryData(workerPlacementQueryKey, view);
			void queryClient.invalidateQueries({ queryKey: resolveQueryKey });
		},
	});
}

function RowNotes({ note, error }: { note?: string; error?: Error | null }) {
	if (!note && !error) return null;
	return (
		<p role={error ? "alert" : undefined} className={cn("px-3 pt-0 pb-4 text-xs leading-relaxed", error ? "text-destructive" : "text-muted-foreground")}>
			{error ? error.message : note}
		</p>
	);
}

/**
 * One row per server with a switch that puts it in the pool or takes it out.
 * The last server stays: a pool needs one.
 */
function PoolServerRows({ hosts, pool, disabled, onChange }: { hosts: WorkerHost[]; pool: string[]; disabled: boolean; onChange: (pool: string[]) => void }) {
	const { t } = useTranslation();
	return hosts.map((host) => {
		const member = pool.includes(host.name);
		return (
			<SettingsRow
				key={host.name}
				className="rounded-none"
				icon={Server}
				label={host.name}
				description={serverTakesNoWork(host) ? serverStateLabel(host.state, t) : undefined}
				data-testid={`worker-placement-pool-${host.name}`}
			>
				<Switch
					aria-label={t("workerPlacement.poolMember", { name: host.name })}
					checked={member}
					disabled={disabled || (member && pool.length === 1)}
					onCheckedChange={(on) => onChange(on ? [...pool, host.name].sort() : pool.filter((name) => name !== host.name))}
				/>
			</SettingsRow>
		);
	});
}

/**
 * Settings › Servers: where projects without a choice of their own run
 * development work. Shown only with a server registered.
 */
export function GlobalWorkerPlacementSection({ hosts }: { hosts: WorkerHost[] }) {
	const { t } = useTranslation();
	const settings = useWorkerPlacementSettings(hosts.length > 0);
	const save = useSavePlacement("default");
	if (hosts.length === 0) return null;
	const current = save.isPending ? save.variables.runsOn : settings.data?.default;
	const pool = (save.isPending ? save.variables.pool : settings.data?.defaultPool) ?? [];
	const inPool = current === RUNS_ON_POOL;
	const options = placementOptions(hosts, t, { pool: hosts.length > 1 || inPool });
	const busy = settings.isPending || save.isPending;
	return (
		<SettingsSection title={t("workerPlacement.title")} sectionId="worker-placement" grouped>
			<div className="flex w-full flex-col" data-testid="global-worker-placement">
				<SettingsRow className="rounded-none" label={t("workerPlacement.runsOn")} description={t("workerPlacement.globalDescription")}>
					<SettingsOptionMenu
						aria-label={t("workerPlacement.runsOn")}
						value={current ?? ""}
						options={options}
						placeholder={settings.isPending ? t("common.loading") : undefined}
						disabled={busy}
						onChange={(value) => save.mutate({ runsOn: value, pool: value === RUNS_ON_POOL ? startingPool(settings.data?.defaultPool, hosts) : undefined })}
					/>
				</SettingsRow>
				<RowNotes note={inPool ? poolNote(hosts, pool, t) : chosenServerNote(hosts, current, t)} error={save.error ?? settings.error} />
			</div>
			{inPool ? <PoolServerRows hosts={hosts} pool={pool} disabled={busy} onChange={(next) => save.mutate({ runsOn: RUNS_ON_POOL, pool: next })} /> : null}
		</SettingsSection>
	);
}

/**
 * Project settings › General: where this project's development work runs,
 * or the global choice. Shown only with a server registered.
 */
export function ProjectWorkerPlacementSettings({ projectId }: { projectId: string }) {
	const { t } = useTranslation();
	const servers = useServersQuery();
	const hosts = servers.data ?? [];
	const settings = useWorkerPlacementSettings(hosts.length > 0);
	const resolved = useResolvedPlacement(hosts.length > 0 ? { projectId } : undefined);
	const save = useSavePlacement({ projectId });
	if (hosts.length === 0) return null;
	const ownChoice = settings.data?.projects.find((project) => project.projectId === projectId);
	const current = save.isPending ? save.variables.runsOn : settings.data ? ownChoice?.runsOn ?? RUNS_ON_DEFAULT : undefined;
	const pool = (save.isPending ? save.variables.pool : ownChoice?.pool) ?? [];
	const inPool = current === RUNS_ON_POOL;
	const globalChoice = settings.data?.default ?? RUNS_ON_LOCAL;
	const globalLabel = globalChoice === RUNS_ON_LOCAL
		? thisComputerLabel(t)
		: globalChoice === RUNS_ON_POOL ? poolLabel(settings.data?.defaultPool, t) : globalChoice;
	// A project a server can never run (no git origin, a multi-repo workspace)
	// lists the servers, disabled under the reason.
	const reason = resolved.data?.reason;
	const neverOnServer = reason === "no_origin" || reason === "workspace" ? localOnlyReason(reason, t) : undefined;
	const options: SettingsOption<string>[] = [
		{ value: RUNS_ON_DEFAULT, label: t("workerPlacement.followGlobal", { choice: globalLabel }) },
		...placementOptions(hosts, t, { localOnly: neverOnServer, pool: hosts.length > 1 || inPool }),
	];
	const busy = settings.isPending || save.isPending;
	const note = (inPool ? poolNote(hosts, pool, t) : chosenServerNote(hosts, current === RUNS_ON_DEFAULT ? globalChoice : current, t))
		?? (reason === "pipeline" ? t("workerPlacement.pipelineNote") : undefined);
	return (
		<ProjectSettingsSection title={t("workerPlacement.title")} grouped>
			<div className="flex w-full flex-col" data-testid="project-worker-placement">
				<SettingsRow className="rounded-none" label={t("workerPlacement.runsOn")}>
					<SettingsOptionMenu
						aria-label={t("workerPlacement.runsOn")}
						value={current ?? ""}
						options={options}
						placeholder={settings.isPending ? t("common.loading") : undefined}
						disabled={busy}
						onChange={(value) => save.mutate({ runsOn: value, pool: value === RUNS_ON_POOL ? startingPool(ownChoice?.pool, hosts) : undefined })}
					/>
				</SettingsRow>
				<RowNotes note={neverOnServer ?? note} error={save.error ?? settings.error} />
			</div>
			{inPool && !neverOnServer ? <PoolServerRows hosts={hosts} pool={pool} disabled={busy} onChange={(next) => save.mutate({ runsOn: RUNS_ON_POOL, pool: next })} /> : null}
		</ProjectSettingsSection>
	);
}

/**
 * The New Task composer's "Runs on": starts on where placement would run the
 * task and lets the person pick another place for this one task. Renders
 * nothing while no server is registered.
 */
export function RunsOnPicker({ projectId, pick, onPick, attachments, account, pipeline, disabled, triggerClassName }: {
	projectId: string;
	/** The person's pick for this task; undefined follows placement. */
	pick?: string;
	onPick: (runsOn: string | undefined) => void;
	attachments?: boolean;
	account?: boolean;
	pipeline?: boolean;
	disabled?: boolean;
	triggerClassName?: string;
}) {
	const { t } = useTranslation();
	const servers = useServersQuery();
	const hosts = servers.data ?? [];
	const resolved = useResolvedPlacement(hosts.length > 0 ? { projectId, attachments, account, pipeline } : undefined);
	const localOnly = localOnlyReason(resolved.data?.reason, t);
	// A task that must stay here drops a server picked before it had to.
	const pickedServer = pick !== undefined && pick !== RUNS_ON_LOCAL;
	useEffect(() => {
		if (localOnly && pickedServer) onPick(undefined);
	}, [localOnly, pickedServer, onPick]);
	if (hosts.length === 0 || !resolved.data) return null;
	const value = localOnly ? RUNS_ON_LOCAL : pick ?? resolved.data.runsOn;
	const options = placementOptions(hosts, t, { localOnly, disableUnavailable: true, pool: hosts.length > 1 || value === RUNS_ON_POOL });
	const selected = options.find((option) => option.value === value);
	return (
		<SettingsOptionMenu
			aria-label={`${t("workerPlacement.composerLabel")}: ${selected?.label ?? value}`}
			value={value}
			options={options}
			// Picking what placement chose again follows placement.
			onChange={(next) => onPick(next === resolved.data.runsOn ? undefined : next)}
			disabled={disabled}
			menuAlign="start"
			menuClassName="menu-keeps-icons w-56 max-h-72"
			triggerVariant="ghost"
			triggerClassName={cn(triggerClassName, "w-fit shrink-0")}
			showCaret={false}
			menuItemClassName="gap-2! [&_svg]:text-current!"
			renderTrigger={(option) => (
				<span className="inline-flex min-w-0 items-center gap-1.5" data-testid="runs-on-trigger">
					{value === RUNS_ON_LOCAL
						? <Laptop aria-hidden="true" className="size-icon-sm shrink-0 text-muted-foreground" />
						: value === RUNS_ON_POOL
							? <Layers aria-hidden="true" className="size-icon-sm shrink-0 text-muted-foreground" />
							: <Server aria-hidden="true" className="size-icon-sm shrink-0 text-muted-foreground" />}
					<span className="min-w-0 truncate">{option?.label ?? value}</span>
				</span>
			)}
		/>
	);
}
