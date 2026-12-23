import { CircleAlert, CircleCheck, LoaderCircle, Plus, RefreshCw, WifiOff } from "@/components/app-icons";
import { useCallback, useEffect, useId, useRef, useState, type FormEvent, type ReactNode } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import type { TFunction } from "i18next";
import type { components } from "../../../api/schema";
import { apiClient, apiErrorCode, apiErrorDetails } from "../../lib/api-client";
import { apiErrorException } from "../../lib/api-error-exception";
import { aoBridge } from "../../lib/bridge";
import { CopyButton } from "../chat/CopyButton";
import { ConfirmDialog } from "../ConfirmDialog";
import { Button } from "../ui/button";
import {
	Dialog,
	DialogClose,
	DialogContent,
	DialogDescription,
	DialogTitle,
	settingsDialogBodyClass,
	settingsDialogContentClass,
	settingsDialogFooterClass,
	settingsDialogHeaderClass,
} from "../ui/dialog";
import { Input } from "../ui/input";
import { Label } from "../ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "../ui/select";
import { Switch } from "../ui/switch";
import { SettingsOptionMenu, type SettingsOption } from "./SettingsOptionMenu";
import { OpenServerSignInPage, SERVER_SIGN_IN_POLL_MS, ServerSignInCode } from "./ServerSignInCode";
import { refreshServerCodexAccounts, ServerCodexAccounts } from "./ServerCodexAccounts";
import { SettingsRow } from "./SettingsRow";
import { SettingsSection } from "./SettingsSection";
import { workerHostCapacityText } from "../WorkerHostMark";
import { GlobalWorkerPlacementSection, workerPlacementQueryKey } from "../WorkerPlacement";
import { workspaceQueryKey } from "../../hooks/useWorkspaceQuery";

/**
 * Settings › Servers: the worker hosts this computer is paired with, talked to
 * directly over the LAN through the local daemon. It uses no AO Cloud account.
 * With no server added the section is an empty list and nothing else changes.
 */

export type WorkerHost = components["schemas"]["WorkerHostView"];
type WorkerHostState = WorkerHost["state"];
type WorkerHostSignIn = NonNullable<WorkerHost["signIns"]>[number];
type ServerAgentSignIn = components["schemas"]["WorkerHostAgentSignIn"];

const SIGN_IN_FROM_HERE = new Set(["codex"]);

export const serversQueryKey = ["worker-hosts"] as const;
export const serverSettingsQueryKey = ["worker-host-settings"] as const;
type AutoUpdateChoice = WorkerHost["autoUpdate"];

/** The daemon checks each server every 30 seconds; this keeps the list close behind. */
const REFRESH_MS = 15_000;
/** While a server updates, its progress is read this often. */
const UPDATE_REFRESH_MS = 2_000;
/** A finished update stays noted on its row this long. */
const UPDATED_NOTE_MS = 10 * 60_000;

/** The bounds the daemon enforces (domain.MaxWorkerHost*). */
const LIMITS = {
	workerLimit: { min: 1, max: 64 },
	retentionDays: { min: 1, max: 3650 },
	idleNoticeMinutes: { min: 1, max: 10080 },
} as const;
type LimitField = keyof typeof LIMITS;
const DEFAULT_WORKER_LIMIT = 3;

async function fetchServers(): Promise<WorkerHost[]> {
	const { data, error } = await apiClient.GET("/api/v1/worker-hosts");
	if (error || !data) throw apiErrorException(error);
	return data.hosts;
}

/** Puts refreshed servers into the list, keeping any the refresh did not return. */
function mergeServers(current: WorkerHost[] | undefined, refreshed: WorkerHost[]): WorkerHost[] | undefined {
	if (!current) return current;
	const byName = new Map(refreshed.map((host) => [host.name, host]));
	return current.map((host) => byName.get(host.name) ?? host);
}

/**
 * Refreshes servers on demand: the daemon re-checks them now instead of at its
 * next poll. It tracks which servers are being refreshed and why a refresh
 * failed, per server, and for Refresh all.
 */
function useServerRefresh() {
	const { t } = useTranslation();
	const queryClient = useQueryClient();
	const [refreshing, setRefreshing] = useState<ReadonlySet<string>>(() => new Set());
	const [allRefreshing, setAllRefreshing] = useState(false);
	const [errors, setErrors] = useState<Readonly<Record<string, string>>>({});
	const [allError, setAllError] = useState<string | null>(null);

	const mark = useCallback((names: string[], on: boolean) => {
		setRefreshing((current) => {
			const next = new Set(current);
			for (const name of names) {
				if (on) next.add(name);
				else next.delete(name);
			}
			return next;
		});
	}, []);
	const clearErrors = useCallback((names: string[]) => {
		setErrors((current) => {
			const next = { ...current };
			for (const name of names) delete next[name];
			return next;
		});
	}, []);

	const refresh = useCallback(
		async (name: string) => {
			mark([name], true);
			clearErrors([name]);
			try {
				const { data, error } = await apiClient.POST("/api/v1/worker-hosts/{name}/refresh", { params: { path: { name } } });
				if (error || !data) throw apiErrorException(error);
				queryClient.setQueryData<WorkerHost[]>(serversQueryKey, (current) => mergeServers(current, [data.host]));
				await refreshServerCodexAccounts(queryClient, data.host);
			} catch (caught) {
				const reason = caught instanceof Error && caught.message ? caught.message : t("settings.servers.refreshFailedFallback");
				setErrors((current) => ({ ...current, [name]: reason }));
			} finally {
				mark([name], false);
			}
		},
		[clearErrors, mark, queryClient, t],
	);

	const refreshAll = useCallback(
		async (names: string[]) => {
			setAllRefreshing(true);
			setAllError(null);
			mark(names, true);
			clearErrors(names);
			try {
				const { data, error } = await apiClient.POST("/api/v1/worker-hosts/refresh");
				if (error || !data) throw apiErrorException(error);
				queryClient.setQueryData<WorkerHost[]>(serversQueryKey, (current) => mergeServers(current, data.hosts));
				await Promise.all(data.hosts.map((host) => refreshServerCodexAccounts(queryClient, host)));
			} catch (caught) {
				setAllError(caught instanceof Error && caught.message ? caught.message : t("settings.servers.refreshFailedFallback"));
			} finally {
				mark(names, false);
				setAllRefreshing(false);
			}
		},
		[clearErrors, mark, queryClient, t],
	);

	return { refreshing, allRefreshing, errors, allError, refresh, refreshAll };
}

/** The registered servers, refreshed while shown; shared with the placement controls. */
export function useServersQuery(enabled = true) {
	return useQuery({
		queryKey: serversQueryKey,
		queryFn: fetchServers,
		refetchInterval: (query) => (query.state.data?.some((host) => host.update?.state === "updating") ? UPDATE_REFRESH_MS : REFRESH_MS),
		enabled,
	});
}

export function ServersSection({ titleHidden }: { titleHidden?: boolean }) {
	const { t } = useTranslation();
	const servers = useServersQuery();
	const [adding, setAdding] = useState(false);
	const [editing, setEditing] = useState<WorkerHost | null>(null);
	const [removing, setRemoving] = useState<WorkerHost | null>(null);
	const [forgetting, setForgetting] = useState<WorkerHost | null>(null);
	const [updating, setUpdating] = useState<WorkerHost | null>(null);
	const [resetting, setResetting] = useState<WorkerHost | null>(null);
	const [signingIn, setSigningIn] = useState<{ host: WorkerHost; signIn: WorkerHostSignIn } | null>(null);
	const hosts = servers.data ?? [];
	const refresher = useServerRefresh();

	return (
		<>
			<SettingsSection
				title={t("settings.servers.title")}
				sectionId="servers"
				titleHidden={titleHidden}
				grouped
				action={
					<div className="flex items-center gap-1">
						{hosts.length > 0 ? (
							<Button
								aria-busy={refresher.allRefreshing}
								data-testid="servers-refresh-all"
								disabled={refresher.allRefreshing}
								onClick={() => void refresher.refreshAll(hosts.map((host) => host.name))}
								size="sm"
								type="button"
								variant="quiet"
							>
								<RefreshIcon busy={refresher.allRefreshing} />
								{refresher.allRefreshing ? t("settings.servers.refreshing") : t("settings.servers.refreshAll")}
							</Button>
						) : null}
						<Button onClick={() => setAdding(true)} size="sm" type="button" variant="quiet">
							<Plus aria-hidden="true" className="size-icon-md" />
							{t("settings.servers.add")}
						</Button>
					</div>
				}
			>
				{refresher.allError ? (
					<div className="settings-row-bar text-xs text-error" data-testid="servers-refresh-all-error" role="alert">
						{t("settings.servers.refreshAllFailed", { reason: refresher.allError })}
					</div>
				) : null}
				{servers.isError ? (
					<div className="settings-row-bar text-xs text-error" role="alert">
						{servers.error.message || t("settings.servers.loadFailed")}
					</div>
				) : servers.isPending ? (
					<div className="settings-row-bar text-sm text-settings-muted">{t("common.loading")}</div>
				) : hosts.length === 0 ? (
					<div className="settings-row-bar text-sm text-settings-muted" data-testid="servers-empty">{t("settings.servers.empty")}</div>
				) : (
					hosts.map((host) => (
						<div key={host.hostId + "/" + host.name}>
							<ServerRow
								host={host}
								refreshing={refresher.refreshing.has(host.name)}
								refreshError={refresher.errors[host.name]}
								onRefresh={() => void refresher.refresh(host.name)}
								onEdit={() => setEditing(host)}
								onRemove={() => setRemoving(host)}
								onForget={() => setForgetting(host)}
								onUpdate={() => setUpdating(host)}
								onResetProject={() => setResetting(host)}
								onSignIn={(signIn) => setSigningIn({ host, signIn })}
							/>
							<ServerCodexAccounts host={host} refreshing={refresher.refreshing.has(host.name)} />
						</div>
					))
				)}
			</SettingsSection>
			<GlobalWorkerPlacementSection hosts={hosts} />
			{hosts.length > 0 ? <ServerUpdatesSection /> : null}
			{adding ? <AddServerDialog hosts={hosts} onClose={() => setAdding(false)} /> : null}
			{editing ? (
				<EditServerDialog
					host={editing}
					usage={serverUsageText(servers.isError ? undefined : hosts.find((host) => host.name === editing.name), t)}
					onClose={() => setEditing(null)}
				/>
			) : null}
			{removing ? <RemoveServerDialog host={removing} onClose={() => setRemoving(null)} /> : null}
			{forgetting ? <ForgetServerDialog host={forgetting} onClose={() => setForgetting(null)} /> : null}
			{updating ? <UpdateServerDialog host={updating} onClose={() => setUpdating(null)} /> : null}
			{resetting ? <ResetProjectDialog host={resetting} onClose={() => setResetting(null)} /> : null}
			{signingIn ? <ServerSignInDialog host={signingIn.host} signIn={signingIn.signIn} onClose={() => setSigningIn(null)} /> : null}
		</>
	);
}

export function serverStateLabel(state: WorkerHostState, t: TFunction): string {
	switch (state) {
		case "connected":
			return t("settings.servers.state.connected");
		case "unreachable":
			return t("settings.servers.state.unreachable");
		case "needs_sign_in":
			return t("settings.servers.state.needsSignIn");
		case "needs_update":
			return t("settings.servers.state.needsUpdate");
		default:
			return t("settings.servers.state.checking");
	}
}

function serverUsageText(host: WorkerHost | undefined, t: TFunction): string {
	if (!host) return t("settings.servers.usageUnavailable");
	if (host.state === "unreachable") return t("settings.servers.usageUnreachable");
	if (host.state === "unknown" && !host.checkedAt) return t("settings.servers.usageChecking");
	const limit = host.limitMode === "auto" ? host.capacity?.admittedLimit : host.workerLimit;
	return limit == null
		? t("settings.servers.capacity.workers", { count: host.liveWorkers })
		: t("settings.servers.slots", { used: host.liveWorkers, limit });
}

/** One fixed status slot; the shape differs per state so colour is never the only signal. */
function StateGlyph({ state }: { state: WorkerHostState }) {
	switch (state) {
		case "connected":
			return <CircleCheck aria-hidden="true" className="size-icon-sm text-status-ready" />;
		case "unreachable":
			return <WifiOff aria-hidden="true" className="size-icon-sm text-status-exited" />;
		case "needs_sign_in":
		case "needs_update":
			return <CircleAlert aria-hidden="true" className="size-icon-sm text-status-in-review" />;
		default:
			return (
				<span aria-hidden="true" className="flex size-icon-sm items-center justify-center">
					<span className="size-1.5 rounded-full bg-status-idle" />
				</span>
			);
	}
}

/** What the server needs from the person, in the daemon's words where it gave them. */
export function serverStateDetail(host: WorkerHost, t: TFunction): string | null {
	switch (host.state) {
		case "needs_sign_in":
			return host.stateReason || t("settings.servers.signInFallback");
		case "needs_update":
			return host.stateReason || t("settings.servers.updateFallback");
		default:
			// unreachable, and unknown when a sign-in check was inconclusive.
			return host.stateReason || null;
	}
}

/** Whether this computer offers to update the server now: it is behind and no update is running. */
export function canUpdateServer(host: WorkerHost): boolean {
	return host.updateAvailable && host.update?.state !== "updating";
}

/** The server's last update on its row: progress, the new release, or why it failed with the log tail. */
function ServerUpdateNote({ host }: { host: WorkerHost }) {
	const { t } = useTranslation();
	const update = host.update;
	if (!update) return null;
	switch (update.state) {
		case "updating":
			return (
				<span className="mt-1 block" data-testid="server-update" role="status">
					{t("settings.servers.updating", { version: update.to })}
					{update.message ? <span className="text-settings-muted">{` · ${update.message}`}</span> : null}
				</span>
			);
		case "failed":
			return (
				<span className="mt-1 grid gap-1" data-testid="server-update" role="alert">
					<span className="text-error">{t("settings.servers.updateFailed", { version: update.to, reason: update.message ?? "" })}</span>
					{update.logTail?.length ? (
						<pre
							aria-label={t("settings.servers.updateLog", { name: host.name })}
							className="max-h-32 overflow-auto whitespace-pre-wrap rounded-sm bg-muted px-2 py-1 font-mono text-caption text-muted-foreground"
							data-testid="server-update-log"
						>
							{update.logTail.join("\n")}
						</pre>
					) : null}
				</span>
			);
		default: {
			const finished = update.finishedAt ? Date.parse(update.finishedAt) : Number.NaN;
			if (!Number.isFinite(finished) || Date.now() - finished > UPDATED_NOTE_MS) return null;
			return (
				<span className="mt-1 block text-settings-muted" data-testid="server-update" role="status">
					{t("settings.servers.updated", { version: update.to })}
				</span>
			);
		}
	}
}

async function fetchServerSettings(): Promise<boolean> {
	const { data, error } = await apiClient.GET("/api/v1/worker-host-settings");
	if (error || !data) throw apiErrorException(error);
	return data.autoUpdate;
}

/** Whether servers are kept on this computer's release by default; off until switched on. */
function useServerAutoUpdateDefault(enabled = true) {
	return useQuery({ queryKey: serverSettingsQueryKey, queryFn: fetchServerSettings, enabled });
}

/**
 * Settings › Servers › Updates: keep every server whose own choice is the
 * global one on this computer's release. The daemon updates them after this
 * computer updates, never mid-turn and never to an older release.
 */
function ServerUpdatesSection() {
	const { t } = useTranslation();
	const queryClient = useQueryClient();
	const current = useServerAutoUpdateDefault();
	const save = useMutation({
		mutationFn: async (autoUpdate: boolean) => {
			const { data, error } = await apiClient.PATCH("/api/v1/worker-host-settings", { body: { autoUpdate } });
			if (error || !data) throw apiErrorException(error);
			return data.autoUpdate;
		},
		onSuccess: async (autoUpdate) => {
			queryClient.setQueryData(serverSettingsQueryKey, autoUpdate);
			await queryClient.invalidateQueries({ queryKey: serversQueryKey });
		},
	});
	const failed = save.isError || current.isError;
	return (
		<SettingsSection title={t("settings.servers.autoUpdateTitle")} sectionId="server-updates" grouped>
			<SettingsRow
				data-testid="server-auto-update-default"
				label={t("settings.servers.autoUpdate")}
				description={
					<span className={failed ? "text-error" : undefined} role={failed ? "alert" : undefined}>
						{failed ? t("settings.servers.autoUpdateSaveFailed") : t("settings.servers.autoUpdateHint")}
					</span>
				}
			>
				<Switch
					aria-label={t("settings.servers.autoUpdate")}
					checked={save.isPending ? save.variables : current.data ?? false}
					disabled={current.isPending || save.isPending}
					onCheckedChange={(checked) => save.mutate(checked)}
				/>
			</SettingsRow>
		</SettingsSection>
	);
}

const dateTime = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" });

function formatWhen(value: string | null | undefined): string | null {
	const at = value ? Date.parse(value) : Number.NaN;
	return Number.isFinite(at) ? dateTime.format(at) : null;
}

/** When the server last updated, and where keeping it on this computer's release stands. */
function ServerAutoUpdateNote({ host }: { host: WorkerHost }) {
	const { t } = useTranslation();
	const lastUpdated = formatWhen(host.lastUpdatedAt);
	const auto = host.autoUpdateStatus;
	const running = host.update?.state === "updating";
	let status: ReactNode = null;
	if (auto && !running) {
		switch (auto.state) {
			case "waiting":
				status = <span className="text-settings-muted">{t("settings.servers.autoWaiting", { reason: auto.message ?? "" })}</span>;
				break;
			case "retrying":
				status = <span className="text-error">{t("settings.servers.autoRetrying", { reason: auto.message ?? "", time: formatWhen(auto.nextAttemptAt) ?? "" })}</span>;
				break;
			case "newer":
				status = <span className="text-error">{auto.message || t("settings.servers.autoNewer")}</span>;
				break;
			case "blocked":
				status = <span className="text-error">{t("settings.servers.autoBlocked", { reason: auto.message ?? "" })}</span>;
				break;
		}
	}
	if (!lastUpdated && !status) return null;
	const alert = auto?.state === "retrying" || auto?.state === "newer" || auto?.state === "blocked";
	return (
		<span className="mt-1 grid gap-1" data-testid="server-auto-update">
			{lastUpdated && host.lastUpdatedTo ? (
				<span className="text-settings-muted" data-testid="server-last-updated">
					{t("settings.servers.lastUpdated", { version: host.lastUpdatedTo, date: lastUpdated })}
				</span>
			) : null}
			{status ? (
				<span data-testid="server-auto-update-status" role={alert ? "alert" : "status"}>
					{status}
				</span>
			) : null}
		</span>
	);
}

/** The refresh mark: the arrows at rest, a spinner while a refresh runs. */
function RefreshIcon({ busy }: { busy: boolean }) {
	return busy ? <LoaderCircle aria-hidden="true" className="size-icon-sm animate-spin" /> : <RefreshCw aria-hidden="true" className="size-icon-sm" />;
}

/** The sign-ins a server is missing, each with the command that signs it in there. */
export function missingSignIns(host: WorkerHost): WorkerHostSignIn[] {
	if (host.state !== "needs_sign_in") return [];
	return (host.signIns ?? []).filter((signIn) => signIn.state === "signed_out");
}

/** Each missing sign-in on its own line, with the command to run on the server and a copy button. */
function ServerSignIns({ host, signIns, onSignIn }: { host: WorkerHost; signIns: WorkerHostSignIn[]; onSignIn: (signIn: WorkerHostSignIn) => void }) {
	const { t } = useTranslation();
	return (
		<span className="mt-1 grid gap-1.5" data-testid="server-sign-ins">
			<span>{t("settings.servers.signInNeeded")}</span>
			{signIns.map((signIn) =>
				signIn.fix ? (
					<span key={signIn.id} className="flex items-center gap-2" data-testid="server-sign-in">
						<span className="shrink-0 text-foreground">{signIn.label}</span>
						<Input
							aria-label={t("settings.servers.signInCommand", { label: signIn.label, name: host.name })}
							className="font-mono"
							readOnly
							value={signIn.fix}
							onFocus={(event) => event.currentTarget.select()}
						/>
						<CopyButton text={signIn.fix} label={t("settings.servers.copyCommand")} copiedLabel={t("settings.servers.copied")} compact />
						{SIGN_IN_FROM_HERE.has(signIn.id) ? (
							<Button
								aria-label={t("settings.servers.signInHereLabel", { label: signIn.label, name: host.name })}
								className="shrink-0"
								data-testid="server-sign-in-here"
								onClick={() => onSignIn(signIn)}
								size="sm"
								type="button"
								variant="secondary"
							>
								{t("settings.servers.signInHere")}
							</Button>
						) : null}
					</span>
				) : (
					<span key={signIn.id} data-testid="server-sign-in">
						{t("settings.servers.signInManual", { label: signIn.label })}
					</span>
				),
			)}
			{signIns.filter((signIn) => signIn.id !== "github").length > 1 ? <span>{t("settings.servers.signInAnyAgent")}</span> : null}
		</span>
	);
}

function ServerRow({
	host,
	refreshing,
	refreshError,
	onRefresh,
	onEdit,
	onRemove,
	onForget,
	onUpdate,
	onResetProject,
	onSignIn,
}: {
	host: WorkerHost;
	refreshing: boolean;
	refreshError?: string;
	onRefresh: () => void;
	onEdit: () => void;
	onRemove: () => void;
	onForget: () => void;
	onUpdate: () => void;
	onResetProject: () => void;
	onSignIn: (signIn: WorkerHostSignIn) => void;
}) {
	const { t, i18n } = useTranslation();
	const signIns = missingSignIns(host);
	// The sign-in list says what the reason would, command by command.
	const detail = signIns.length > 0 ? null : serverStateDetail(host, t);
	const command = host.state === "needs_update" ? host.updateCommand : undefined;
	const updatable = canUpdateServer(host);
	// The needs-update notice offers the update itself; any other row that is behind offers it beside Edit.
	const updateInNotice = updatable && host.state === "needs_update";
	const updateButton = (
		<Button aria-label={t("settings.servers.updateLabel", { name: host.name })} data-testid="server-update-button" onClick={onUpdate} size="sm" type="button" variant={updateInNotice ? "secondary" : "quiet"}>
			{t("settings.servers.update")}
		</Button>
	);
	return (
		<SettingsRow
			data-testid="server-row"
			data-state={host.state}
			leading={<StateGlyph state={host.state} />}
			label={host.name}
			description={
				<>
					<span className="font-mono">{host.url}</span>
					{" · "}
					<span data-testid="server-state">{serverStateLabel(host.state, t)}</span>
					{" · "}
					<span className="tabular-nums" data-testid="server-slots">
						{serverUsageText(host, t)}
					</span>
					{host.version ? (
						<>
							{" · "}
							<span className="tabular-nums" data-testid="server-release">
								{t("settings.servers.release", { version: host.version })}
							</span>
						</>
					) : null}
					{host.capacity ? (
						<span className="mt-1 block">
							{host.capacity.pressureReason ? <>{t("settings.servers.capacity.pressure")}{" · "}</> : null}
							{workerHostCapacityText(host.capacity, t, i18n.resolvedLanguage)}
						</span>
					) : null}
					{detail ? <span className="mt-1 block" data-testid="server-detail">{detail}</span> : null}
					{host.accountHandoff === "pending" || host.accountHandoff === "needs_update" ? (
						<span className="mt-1 block" data-testid="server-account-handoff">
							{host.accountHandoff === "pending" ? t("settings.servers.accountHandoffPending") : t("settings.servers.accountHandoffNeedsUpdate")}
						</span>
					) : null}
					{signIns.length > 0 ? <ServerSignIns host={host} signIns={signIns} onSignIn={onSignIn} /> : null}
					{refreshError ? (
						<span className="mt-1 block text-error" data-testid="server-refresh-error" role="alert">
							{t("settings.servers.refreshFailed", { reason: refreshError })}
						</span>
					) : null}
					{updateInNotice ? <span className="mt-1.5 flex">{updateButton}</span> : null}
					<ServerUpdateNote host={host} />
					<ServerAutoUpdateNote host={host} />
					{command ? (
						<span className="mt-1.5 flex items-center gap-2">
							<Input
								aria-label={t("settings.servers.updateCommand", { name: host.name })}
								className="font-mono"
								readOnly
								value={command}
								onFocus={(event) => event.currentTarget.select()}
							/>
							<CopyButton text={command} label={t("settings.servers.copyCommand")} copiedLabel={t("settings.servers.copied")} compact />
						</span>
					) : null}
				</>
			}
		>
			<Button
				aria-busy={refreshing}
				aria-label={refreshing ? t("settings.servers.refreshingLabel", { name: host.name }) : t("settings.servers.refreshLabel", { name: host.name })}
				data-testid="server-refresh-button"
				disabled={refreshing}
				onClick={onRefresh}
				size="sm"
				type="button"
				variant="quiet"
			>
				<RefreshIcon busy={refreshing} />
				{t("settings.servers.refresh")}
			</Button>
			{updatable && !updateInNotice ? updateButton : null}
			<Button aria-label={t("settings.servers.editLabel", { name: host.name })} onClick={onEdit} size="sm" type="button" variant="quiet">
				{t("settings.servers.edit")}
			</Button>
			{host.projects?.length ? (
				<Button aria-label={t("settings.servers.resetProjectLabel", { name: host.name })} onClick={onResetProject} size="sm" type="button" variant="destructive-ghost">
					{t("settings.servers.resetProject")}
				</Button>
			) : null}
			<Button aria-label={t("settings.servers.removeLabel", { name: host.name })} onClick={onRemove} size="sm" type="button" variant="destructive-ghost">
				{t("settings.servers.remove")}
			</Button>
			{host.state === "unreachable" ? (
				<Button aria-label={t("settings.servers.forgetLabel", { name: host.name })} onClick={onForget} size="sm" type="button" variant="destructive-ghost">
					{t("settings.servers.forget")}
				</Button>
			) : null}
		</SettingsRow>
	);
}

type FieldErrors = Partial<Record<"name" | "url" | "password" | LimitField | AutoField | "form", string>>;

/**
 * Puts a refused pairing next to the field it is about, in words that say what
 * to do. Only the host's own wrong-password answer reads as a rejected
 * password; any other refusal shows the daemon's reason with its code.
 */
export function pairErrorFor(error: Error, t: TFunction): FieldErrors {
	const cause = error.cause;
	const code = apiErrorCode(cause);
	const message = error.message;
	switch (code) {
		case "WORKER_HOST_PASSWORD_REJECTED":
			return { password: t("settings.servers.errors.passwordRejected") };
		case "WORKER_HOST_PASSWORD_REQUIRED":
			return { password: t("settings.servers.errors.passwordRequired") };
		case "WORKER_HOST_UNREACHABLE":
			return { url: t("settings.servers.errors.unreachable") };
		case "WORKER_HOST_IS_LOCAL":
			return { url: t("settings.servers.errors.isLocal") };
		case "WORKER_HOST_URL_INVALID":
			return { url: message };
		case "WORKER_HOST_NAME_INVALID":
		case "WORKER_HOST_NAME_TAKEN":
			return { name: message };
		case "WORKER_HOST_SETTINGS_INVALID":
			return limitErrorFor(error);
		default:
			if (!message) return { form: t("settings.servers.errors.pairFailed") };
			return { form: code ? t("settings.servers.errors.refused", { message, code }) : message };
	}
}

function limitErrorFor(error: Error): FieldErrors {
	const field = apiErrorDetails(error.cause)?.field;
	return typeof field === "string" && (field in LIMITS || field in AUTO_FIELDS) ? { [field]: error.message } : { form: error.message };
}

/** A whole number inside the field's bounds, or null. */
function parseLimit(raw: string, field: LimitField): number | null {
	if (!/^\d+$/.test(raw.trim())) return null;
	const value = Number(raw);
	const { min, max } = LIMITS[field];
	return value >= min && value <= max ? value : null;
}

const RELEASE_VERSION = /^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$/;

/** The command that prepares an Ubuntu server for this computer's release, or null for a build without one. */
export function serverSetupCommand(version: string | undefined): string | null {
	const release = version?.replace(/^v/, "");
	if (!release || !RELEASE_VERSION.test(release)) return null;
	return `curl -fsSL https://raw.githubusercontent.com/biz-direct/agent-orchestrator/v${release}/scripts/provision-worker-host.sh | bash -s -- --version ${release}`;
}

function AddServerDialog({ hosts, onClose }: { hosts: WorkerHost[]; onClose: () => void }) {
	const { t } = useTranslation();
	const queryClient = useQueryClient();
	const formId = useId();
	const [name, setName] = useState("");
	const [url, setUrl] = useState("");
	const [password, setPassword] = useState("");
	const [editedLimit, setEditedLimit] = useState<string | null>(null);
	const appVersion = useQuery({ queryKey: ["app-version"], queryFn: () => aoBridge.app.getVersion() });
	const setupCommand = serverSetupCommand(appVersion.data);
	const savedLimit = hosts.find((host) => host.name === name.trim())?.workerLimit;
	const workerLimit = editedLimit ?? String(savedLimit ?? DEFAULT_WORKER_LIMIT);
	// Only a limit the user typed is sent: a new server gets the daemon's
	// default, and pairing a server again keeps the limit it already has.
	const [errors, setErrors] = useState<FieldErrors>({});
	const pair = useMutation({
		mutationFn: async () => {
			const limit = editedLimit === null ? null : parseLimit(editedLimit, "workerLimit");
			const { data, error } = await apiClient.POST("/api/v1/worker-hosts", {
				body: { name: name.trim(), url: url.trim(), password, ...(limit === null ? {} : { workerLimit: limit }) },
			});
			if (error || !data) throw apiErrorException(error);
			return data.host;
		},
		onSuccess: async () => {
			await queryClient.invalidateQueries({ queryKey: serversQueryKey });
			onClose();
		},
		onError: (error) => setErrors(pairErrorFor(error, t)),
	});
	const busy = pair.isPending;
	const canSubmit = !busy && name.trim() !== "" && url.trim() !== "" && password !== "" && workerLimit.trim() !== "";
	const submit = (event: FormEvent) => {
		event.preventDefault();
		if (!canSubmit) return;
		if (parseLimit(workerLimit, "workerLimit") === null) {
			setErrors({ workerLimit: t("settings.servers.errors.range", { ...LIMITS.workerLimit }) });
			return;
		}
		setErrors({});
		pair.mutate();
	};
	const edit = (field: keyof FieldErrors, set: (value: string) => void) => (value: string) => {
		set(value);
		setErrors((current) => (current[field] || current.form ? { ...current, [field]: undefined, form: undefined } : current));
	};

	return (
		<Dialog open onOpenChange={(open) => !open && !busy && onClose()}>
			<DialogContent className={settingsDialogContentClass} showCloseButton={false}>
				<div className={settingsDialogHeaderClass}>
					<DialogTitle className="settings-dialog-title">{t("settings.servers.addTitle")}</DialogTitle>
					<DialogDescription className="text-sm text-settings-muted">{t("settings.servers.takeoverWarning")}</DialogDescription>
				</div>
				<form className={settingsDialogBodyClass} id={formId} noValidate onSubmit={submit}>
					{setupCommand ? (
						<Field label={t("settings.servers.setupCommand")}>
							{(props) => (
								<span className="flex items-center gap-2">
									<Input {...props} className="font-mono" data-testid="server-setup-command" readOnly value={setupCommand} onFocus={(event) => event.currentTarget.select()} />
									<CopyButton text={setupCommand} label={t("settings.servers.copyCommand")} copiedLabel={t("settings.servers.copied")} compact />
								</span>
							)}
						</Field>
					) : null}
					<Field label={t("settings.servers.name")} error={errors.name}>
						{(props) => <Input {...props} autoFocus maxLength={32} placeholder={t("settings.servers.namePlaceholder")} value={name} onChange={(event) => edit("name", setName)(event.target.value)} />}
					</Field>
					<Field label={t("settings.servers.address")} error={errors.url}>
						{(props) => <Input {...props} className="font-mono" placeholder={t("settings.servers.addressPlaceholder")} value={url} onChange={(event) => edit("url", setUrl)(event.target.value)} />}
					</Field>
					<Field label={t("settings.servers.password")} hint={t("settings.servers.passwordHint")} error={errors.password}>
						{(props) => <Input {...props} autoComplete="off" type="password" value={password} onChange={(event) => edit("password", setPassword)(event.target.value)} />}
					</Field>
					<Field label={t("settings.servers.workerLimit")} error={errors.workerLimit}>
						{(props) => <Input {...props} className="w-24" inputMode="numeric" max={LIMITS.workerLimit.max} min={LIMITS.workerLimit.min} type="number" value={workerLimit} onChange={(event) => edit("workerLimit", setEditedLimit)(event.target.value)} />}
					</Field>
					{errors.form ? <p className="text-xs text-error" role="alert">{errors.form}</p> : null}
				</form>
				<div className={settingsDialogFooterClass}>
					<DialogClose asChild>
						<Button disabled={busy} type="button" variant="secondary">{t("confirm.cancel")}</Button>
					</DialogClose>
					<Button disabled={!canSubmit} form={formId} type="submit" variant="primary">
						{busy ? t("settings.servers.pairing") : t("settings.servers.pair")}
					</Button>
				</div>
			</DialogContent>
		</Dialog>
	);
}

type AutoLimit = components["schemas"]["WorkerHostAutoLimitChange"];
type LimitMode = "fixed" | "auto";

const AUTO_FIELDS = {
	memoryTarget: { label: "settings.servers.capacity.memoryTarget", min: 1, max: 100, step: "any" },
	minFreeGB: { label: "settings.servers.capacity.minFree", min: 0, max: undefined, step: "any" },
	loadPerCore: { label: "settings.servers.capacity.loadLimit", min: Number.MIN_VALUE, max: undefined, step: "any" },
	maxWorkers: { label: "settings.servers.capacity.maxWorkers", min: 0, max: 64, step: 1 },
	footprintGB: { label: "settings.servers.capacity.footprint", min: 0, max: undefined, step: "any" },
} as const;
type AutoField = keyof typeof AUTO_FIELDS;

function EditServerDialog({ host, usage, onClose }: { host: WorkerHost; usage: string; onClose: () => void }) {
	const { t } = useTranslation();
	const queryClient = useQueryClient();
	const formId = useId();
	const [values, setValues] = useState<Record<LimitField, string>>({
		workerLimit: String(host.workerLimit),
		retentionDays: String(host.retentionDays),
		idleNoticeMinutes: String(host.idleNoticeMinutes),
	});
	const [limitMode, setLimitMode] = useState<LimitMode>(host.limitMode ?? "fixed");
	const [loadEnabled, setLoadEnabled] = useState((host.autoLimit?.loadPerCore ?? 0) > 0);
	const [autoValues, setAutoValues] = useState<Record<AutoField, string>>({
		memoryTarget: String(host.autoLimit?.memoryTarget ?? 80),
		minFreeGB: String(host.autoLimit?.minFreeGB ?? 4),
		loadPerCore: String(host.autoLimit?.loadPerCore || 1.5),
		maxWorkers: String(host.autoLimit?.maxWorkers || ""),
		footprintGB: String(host.autoLimit?.footprintGB || ""),
	});
	const supportsAuto = host.supportsAutoLimit || limitMode === "auto";
	const limitOptions: SettingsOption<LimitMode>[] = [
		{ value: "fixed", label: t("settings.servers.capacity.fixed") },
		{ value: "auto", label: t("settings.servers.capacity.auto"), disabled: !supportsAuto },
	];
	const [autoUpdate, setAutoUpdate] = useState<AutoUpdateChoice>(host.autoUpdate);
	const autoDefault = useServerAutoUpdateDefault();
	const autoLabelId = useId();
	const [errors, setErrors] = useState<FieldErrors>({});
	const save = useMutation({
		mutationFn: async (body: components["schemas"]["UpdateWorkerHostRequest"]) => {
			const { data, error } = await apiClient.PATCH("/api/v1/worker-hosts/{name}", {
				params: { path: { name: host.name } },
				body,
			});
			if (error || !data) throw apiErrorException(error);
			return data.host;
		},
		onSuccess: async () => {
			await queryClient.invalidateQueries({ queryKey: serversQueryKey });
			onClose();
		},
		onError: (error) => setErrors(apiErrorCode(error.cause) === "WORKER_HOST_AUTO_LIMIT_UNSUPPORTED"
			? { form: t("settings.servers.capacity.updateRequired") }
			: limitErrorFor(error)),
	});
	const busy = save.isPending;
	const submit = (event: FormEvent) => {
		event.preventDefault();
		if (busy) return;
		const fields: LimitField[] = limitMode === "auto" ? ["retentionDays", "idleNoticeMinutes"] : ["workerLimit", "retentionDays", "idleNoticeMinutes"];
		const invalid: FieldErrors = {};
		const body: components["schemas"]["UpdateWorkerHostRequest"] = {};
		for (const field of fields) {
			const value = parseLimit(values[field], field);
			if (value === null) invalid[field] = t("settings.servers.errors.range", { ...LIMITS[field] });
			else body[field] = value;
		}
		if (limitMode === "auto") {
			const policy: AutoLimit = {};
			for (const key of Object.keys(AUTO_FIELDS) as AutoField[]) {
				const { min, max, step } = AUTO_FIELDS[key];
				const raw = autoValues[key].trim();
				const optional = key === "maxWorkers" || key === "footprintGB";
				const value = key === "loadPerCore" && !loadEnabled ? 0 : Number(raw);
				if (key === "loadPerCore" && !loadEnabled) policy[key] = 0;
				else if ((!raw && !optional) || !Number.isFinite(value) || value < min || (max !== undefined && value > max) || (step === 1 && !Number.isInteger(value))) {
					invalid[key] = t("settings.servers.capacity.invalidNumber");
				} else {
					policy[key] = value;
				}
			}
			body.limitMode = "auto";
			body.autoLimit = policy;
		}
		setErrors(invalid);
		if (Object.keys(invalid).length === 0) save.mutate(autoUpdate === host.autoUpdate ? body : { ...body, autoUpdate });
	};
	const globalChoice = autoDefault.data ? t("settings.servers.autoUpdateOn") : t("settings.servers.autoUpdateOff");
	const autoOptions: SettingsOption<AutoUpdateChoice>[] = [
		{ value: "default", label: t("settings.servers.autoUpdateFollow", { choice: globalChoice }) },
		{ value: "on", label: t("settings.servers.autoUpdateOn") },
		{ value: "off", label: t("settings.servers.autoUpdateOff") },
	];
	const field = (key: LimitField, label: string, hint: string, width: string) => (
		<Field label={label} hint={hint} error={errors[key]}>
			{(props) => (
				<Input
					{...props}
					className={width}
					inputMode="numeric"
					max={LIMITS[key].max}
					min={LIMITS[key].min}
					type="number"
					value={values[key]}
					onChange={(event) => {
						const next = event.target.value;
						setValues((current) => ({ ...current, [key]: next }));
						setErrors((current) => (current[key] || current.form ? { ...current, [key]: undefined, form: undefined } : current));
					}}
				/>
			)}
		</Field>
	);

	const autoField = (key: AutoField) => {
		const { label, min, max, step } = AUTO_FIELDS[key];
		return (
			<Field label={t(label)} error={errors[key]}>
				{(props) => (
					<Input
						{...props}
						type="number"
						min={min}
						max={max}
						step={step}
						value={autoValues[key]}
						onChange={(event) => {
							const value = event.target.value;
							setAutoValues((current) => ({ ...current, [key]: value }));
							setErrors((current) => ({ ...current, [key]: undefined, form: undefined }));
						}}
					/>
				)}
			</Field>
		);
	};

	return (
		<Dialog open onOpenChange={(open) => !open && !busy && onClose()}>
			<DialogContent className={settingsDialogContentClass} showCloseButton={false}>
				<div className={settingsDialogHeaderClass}>
					<DialogTitle className="settings-dialog-title">{t("settings.servers.editTitle", { name: host.name })}</DialogTitle>
					<DialogDescription className="text-control tabular-nums text-muted-foreground">{usage}</DialogDescription>
				</div>
				<form className={settingsDialogBodyClass} id={formId} noValidate onSubmit={submit}>
					<Field label={t("settings.servers.capacity.mode")} hint={supportsAuto ? undefined : t("settings.servers.capacity.updateRequired")}>
						{(props) => <SettingsOptionMenu<LimitMode> {...props} aria-label={t("settings.servers.capacity.mode")} options={limitOptions} value={limitMode} onChange={setLimitMode} disabled={busy} />}
					</Field>
					{limitMode === "auto" ? (
						<>
							<div className="grid grid-cols-2 gap-3">
								{autoField("memoryTarget")}
								{autoField("minFreeGB")}
								{autoField("maxWorkers")}
								{autoField("footprintGB")}
							</div>
							<Field label={t("settings.servers.capacity.enableLoad")}>
								{(props) => <Switch {...props} checked={loadEnabled} onCheckedChange={setLoadEnabled} disabled={busy} />}
							</Field>
							{loadEnabled ? autoField("loadPerCore") : null}
						</>
					) : field("workerLimit", t("settings.servers.workerLimit"), t("settings.servers.workerLimitHint"), "w-24")}
					{field("retentionDays", t("settings.servers.retentionDays"), t("settings.servers.retentionHint"), "w-24")}
					{field("idleNoticeMinutes", t("settings.servers.idleNoticeMinutes"), t("settings.servers.idleNoticeHint"), "w-24")}
					<div className="grid gap-1.5">
						<span className="text-xs text-muted-foreground" id={autoLabelId}>
							{t("settings.servers.autoUpdateChoice")}
						</span>
						<div className="flex" data-testid="server-auto-update-choice">
							<SettingsOptionMenu
								aria-label={t("settings.servers.autoUpdateChoice")}
								aria-describedby={`${autoLabelId}-hint`}
								menuAlign="start"
								value={autoUpdate}
								options={autoOptions}
								disabled={busy}
								onChange={setAutoUpdate}
							/>
						</div>
						<span className="text-xs text-muted-foreground" id={`${autoLabelId}-hint`}>{t("settings.servers.autoUpdateChoiceHint")}</span>
					</div>
					{errors.form ? <p className="text-xs text-error" role="alert">{errors.form}</p> : null}
				</form>
				<div className={settingsDialogFooterClass}>
					<DialogClose asChild>
						<Button disabled={busy} type="button" variant="secondary">{t("confirm.cancel")}</Button>
					</DialogClose>
					<Button disabled={busy} form={formId} type="submit" variant="primary">{t("settings.servers.save")}</Button>
				</div>
			</DialogContent>
		</Dialog>
	);
}

/** A live worker that keeps a server from being removed, as the daemon lists it. */
type LiveWorker = { id: string; name?: string; projectId?: string };

/** Why the daemon refused the removal: the server still runs workers started from here. */
type LiveWorkersRefusal = { workers: LiveWorker[]; starting: number; unreachable: boolean };

export function liveWorkersRefusal(error: Error, code = "WORKER_HOST_HAS_LIVE_WORKERS"): LiveWorkersRefusal | null {
	if (apiErrorCode(error.cause) !== code) return null;
	const details = apiErrorDetails(error.cause) ?? {};
	const workers = Array.isArray(details.workers)
		? details.workers.filter((worker): worker is LiveWorker => typeof worker === "object" && worker !== null && typeof (worker as LiveWorker).id === "string")
		: Array.isArray(details.sessions)
			? details.sessions.filter((id): id is string => typeof id === "string").map((id) => ({ id }))
			: [];
	return {
		workers,
		starting: typeof details.starting === "number" ? details.starting : 0,
		unreachable: details.unreachable === true,
	};
}

/**
 * Removing a server forgets it and its credential, and sends what ran on it
 * back to this computer. The daemon refuses while the server still runs
 * workers started from here; the dialog then lists them so they can be
 * stopped first, and Remove tries again.
 */
function RemoveServerDialog({ host, onClose }: { host: WorkerHost; onClose: () => void }) {
	const { t } = useTranslation();
	const queryClient = useQueryClient();
	const [refusal, setRefusal] = useState<LiveWorkersRefusal | null>(null);
	const [error, setError] = useState<string | null>(null);
	const remove = useMutation({
		mutationFn: async () => {
			const { error } = await apiClient.DELETE("/api/v1/worker-hosts/{name}", { params: { path: { name: host.name } } });
			if (error) throw apiErrorException(error);
		},
		onSuccess: async () => {
			await Promise.all([
				queryClient.invalidateQueries({ queryKey: serversQueryKey }),
				queryClient.invalidateQueries({ queryKey: workerPlacementQueryKey }),
				queryClient.invalidateQueries({ queryKey: workspaceQueryKey }),
			]);
			onClose();
		},
		onError: (caught) => {
			const live = liveWorkersRefusal(caught);
			setRefusal(live);
			setError(live ? null : caught.message || t("settings.servers.removeFailed"));
		},
	});
	const busy = remove.isPending;
	return (
		<ConfirmDialog
			open
			onOpenChange={(open) => !open && !busy && onClose()}
			title={t("settings.servers.removeTitle", { name: host.name })}
			description={t("settings.servers.removeDescription")}
			confirmLabel={t("settings.servers.remove")}
			destructive
			busy={busy}
			busyLabel={t("settings.servers.removing")}
			error={error}
			onConfirm={() => {
				setError(null);
				remove.mutate();
			}}
		>
			{refusal ? (
				<div className="grid gap-1.5" data-testid="server-live-workers" role="alert">
					<p className="text-xs text-error">{t("settings.servers.liveWorkers", { name: host.name })}</p>
					{refusal.workers.length > 0 ? (
						<ul className="grid gap-1 text-xs">
							{refusal.workers.map((worker) => (
								<li key={worker.id}>
									<span className="font-mono">{worker.id}</span>
									{worker.name ? <span className="text-settings-muted">{` · ${worker.name}`}</span> : null}
								</li>
							))}
						</ul>
					) : null}
					{refusal.starting > 0 ? <p className="text-xs text-settings-muted">{t("settings.servers.liveWorkersStarting", { count: refusal.starting })}</p> : null}
					{refusal.unreachable ? <p className="text-xs text-settings-muted">{t("settings.servers.liveWorkersUnreachable")}</p> : null}
				</div>
			) : null}
		</ConfirmDialog>
	);
}

type UnpushedBranch = { branch: string; reason?: string; sessions?: string[] };

/** Why the daemon refused the reset: branches in the server's copy hold commits no remote has. */
export function unpushedBranchesRefusal(error: Error): UnpushedBranch[] | null {
	if (apiErrorCode(error.cause) !== "WORKER_HOST_PROJECT_HAS_UNPUSHED_BRANCHES") return null;
	const branches = apiErrorDetails(error.cause)?.branches;
	if (!Array.isArray(branches)) return [];
	return branches.filter((item): item is UnpushedBranch => typeof item === "object" && item !== null && typeof (item as UnpushedBranch).branch === "string");
}

/**
 * Resetting a project's copy on a server has the server unregister that
 * project and delete its clone, so the next spawn there clones the project's
 * current origin. The daemon refuses while workers of the project run there;
 * the dialog then lists them, as Remove does.
 */
function ResetProjectDialog({ host, onClose }: { host: WorkerHost; onClose: () => void }) {
	const { t } = useTranslation();
	const queryClient = useQueryClient();
	const projects = host.projects ?? [];
	const [projectId, setProjectId] = useState(projects[0] ?? "");
	const [refusal, setRefusal] = useState<LiveWorkersRefusal | null>(null);
	const [unpushed, setUnpushed] = useState<UnpushedBranch[] | null>(null);
	const [error, setError] = useState<string | null>(null);
	const reset = useMutation({
		mutationFn: async () => {
			const { error } = await apiClient.POST("/api/v1/worker-hosts/{name}/projects/{projectId}/reset", {
				params: { path: { name: host.name, projectId } },
			});
			if (error) throw apiErrorException(error);
		},
		onSuccess: async () => {
			await queryClient.invalidateQueries({ queryKey: serversQueryKey });
			onClose();
		},
		onError: (caught) => {
			const live = liveWorkersRefusal(caught, "WORKER_HOST_PROJECT_HAS_LIVE_WORKERS");
			const branches = unpushedBranchesRefusal(caught);
			setRefusal(live);
			setUnpushed(branches);
			setError(live || branches ? null : caught.message || t("settings.servers.resetProjectFailed"));
		},
	});
	const busy = reset.isPending;
	return (
		<ConfirmDialog
			open
			onOpenChange={(open) => !open && !busy && onClose()}
			title={t("settings.servers.resetProjectTitle", { name: host.name })}
			description={t("settings.servers.resetProjectDescription")}
			confirmLabel={t("settings.servers.resetProjectConfirm")}
			destructive
			busy={busy}
			busyLabel={t("settings.servers.resettingProject")}
			confirmDisabled={!projectId}
			error={error}
			onConfirm={() => {
				setError(null);
				reset.mutate();
			}}
		>
			<div className="grid gap-1.5">
				<Label>{t("settings.servers.resetProjectPick")}</Label>
				<Select
					value={projectId}
					onValueChange={(next) => {
						setProjectId(next);
						setRefusal(null);
						setUnpushed(null);
						setError(null);
					}}
				>
					<SelectTrigger size="sm" className="w-full text-control" aria-label={t("settings.servers.resetProjectPick")} data-testid="reset-project-select">
						<SelectValue />
					</SelectTrigger>
					<SelectContent position="popper" side="bottom" align="start" sideOffset={4} className="max-h-64">
						{projects.map((id) => (
							<SelectItem key={id} value={id}>
								{id}
							</SelectItem>
						))}
					</SelectContent>
				</Select>
			</div>
			{refusal ? (
				<div className="grid gap-1.5" data-testid="reset-project-live-workers" role="alert">
					<p className="text-xs text-error">{t("settings.servers.resetProjectLiveWorkers", { name: host.name })}</p>
					{refusal.workers.length > 0 ? (
						<ul className="grid gap-1 text-xs">
							{refusal.workers.map((worker) => (
								<li key={worker.id}>
									<span className="font-mono">{worker.id}</span>
									{worker.name ? <span className="text-settings-muted">{` · ${worker.name}`}</span> : null}
								</li>
							))}
						</ul>
					) : null}
					{refusal.starting > 0 ? <p className="text-xs text-settings-muted">{t("settings.servers.liveWorkersStarting", { count: refusal.starting })}</p> : null}
					{refusal.unreachable ? <p className="text-xs text-settings-muted">{t("settings.servers.liveWorkersUnreachable")}</p> : null}
				</div>
			) : null}
			{unpushed ? (
				<div className="grid gap-1.5" data-testid="reset-project-unpushed" role="alert">
					<p className="text-xs text-error">{t("settings.servers.resetProjectUnpushed", { name: host.name })}</p>
					{unpushed.length > 0 ? (
						<ul className="grid gap-1 text-xs">
							{unpushed.map((item) => (
								<li key={item.branch}>
									<span className="font-mono">{item.branch}</span>
									{item.sessions?.length ? <span className="text-settings-muted">{` · ${item.sessions.join(", ")}`}</span> : null}
								</li>
							))}
						</ul>
					) : null}
				</div>
			) : null}
		</ConfirmDialog>
	);
}

/** Why the daemon refused the update: restarting the server would stop these sessions. */
export function updateStopsSessions(error: Error): string[] | null {
	if (apiErrorCode(error.cause) !== "WORKER_HOST_UPDATE_WOULD_STOP_WORKERS") return null;
	const sessions = apiErrorDetails(error.cause)?.sessions;
	return Array.isArray(sessions) ? sessions.filter((id): id is string => typeof id === "string") : [];
}

/**
 * Updating a server asks it, over the paired channel, to install this
 * computer's release and restart its service; running workers keep going and
 * the pairing stays. When the restart would stop its sessions the daemon
 * refuses and lists them, and the dialog offers to update anyway.
 */
function UpdateServerDialog({ host, onClose }: { host: WorkerHost; onClose: () => void }) {
	const { t } = useTranslation();
	const queryClient = useQueryClient();
	const [stopping, setStopping] = useState<string[] | null>(null);
	const [error, setError] = useState<string | null>(null);
	const update = useMutation({
		mutationFn: async (force: boolean) => {
			const { data, error } = await apiClient.POST("/api/v1/worker-hosts/{name}/update", {
				params: { path: { name: host.name } },
				body: force ? { force: true } : {},
			});
			if (error || !data) throw apiErrorException(error);
			return data.host;
		},
		onSuccess: async () => {
			await queryClient.invalidateQueries({ queryKey: serversQueryKey });
			onClose();
		},
		onError: (caught) => {
			const sessions = updateStopsSessions(caught);
			setStopping(sessions);
			setError(sessions ? null : caught.message || t("settings.servers.updateStartFailed"));
		},
	});
	const busy = update.isPending;
	return (
		<ConfirmDialog
			open
			onOpenChange={(open) => !open && !busy && onClose()}
			title={t("settings.servers.updateTitle", { name: host.name })}
			description={t("settings.servers.updateDescription")}
			confirmLabel={stopping ? t("settings.servers.updateAnyway") : t("settings.servers.update")}
			destructive={stopping !== null}
			busy={busy}
			busyLabel={t("settings.servers.updateStarting")}
			error={error}
			onConfirm={() => {
				setError(null);
				update.mutate(stopping !== null);
			}}
		>
			{stopping ? (
				<div className="grid gap-1.5" data-testid="server-update-stops" role="alert">
					<p className="text-xs text-error">{t("settings.servers.updateStopsSessions", { name: host.name })}</p>
					{stopping.length > 0 ? (
						<ul className="grid gap-1 text-xs">
							{stopping.map((id) => (
								<li className="font-mono" key={id}>
									{id}
								</li>
							))}
						</ul>
					) : null}
				</div>
			) : null}
		</ConfirmDialog>
	);
}

function ServerSignInDialog({ host, signIn, onClose }: { host: WorkerHost; signIn: WorkerHostSignIn; onClose: () => void }) {
	const { t } = useTranslation();
	const queryClient = useQueryClient();
	const [started, setStarted] = useState<ServerAgentSignIn | null>(null);
	const [error, setError] = useState<string | null>(null);
	const startedOnce = useRef(false);
	const path = { name: host.name, agent: signIn.id };

	const start = useCallback(async () => {
		setError(null);
		setStarted(null);
		const { data, error: failure } = await apiClient.POST("/api/v1/worker-hosts/{name}/agents/{agent}/sign-in", { params: { path: { name: host.name, agent: signIn.id } } });
		if (failure || !data) {
			setError(apiErrorException(failure).message || t("settings.servers.signInStartFailed"));
			return;
		}
		setStarted(data);
	}, [host.name, signIn.id, t]);

	useEffect(() => {
		if (startedOnce.current) return;
		startedOnce.current = true;
		void start();
	}, [start]);

	const poll = useQuery({
		queryKey: ["worker-host-sign-in", host.name, signIn.id, started?.id],
		enabled: started?.status === "running",
		refetchOnWindowFocus: false,
		refetchInterval: (query) => (query.state.data && query.state.data.status !== "running" ? false : SERVER_SIGN_IN_POLL_MS),
		queryFn: async () => {
			const { data, error: failure } = await apiClient.GET("/api/v1/worker-hosts/{name}/agents/{agent}/sign-in/{operationId}", {
				params: { path: { ...path, operationId: started!.id } },
			});
			if (failure || !data) throw apiErrorException(failure);
			return data;
		},
	});
	const current = poll.data ?? started;
	const status = current?.status;
	const server = current?.server;
	const loginUrl = status === "running" ? current?.loginUrl : undefined;

	useEffect(() => {
		if (server) queryClient.setQueryData<WorkerHost[]>(serversQueryKey, (hosts) => mergeServers(hosts, [server]));
	}, [queryClient, server]);

	const close = () => {
		if (status === "running" && current) {
			void apiClient.DELETE("/api/v1/worker-hosts/{name}/agents/{agent}/sign-in/{operationId}", { params: { path: { ...path, operationId: current.id } } });
		}
		onClose();
	};
	const ended = status !== undefined && status !== "running" && status !== "succeeded";
	const failure = error ?? (poll.isError ? poll.error.message : null) ?? (ended ? t(status === "timed_out" ? "settings.servers.signInExpired" : "settings.servers.signInFailed") : null);

	return (
		<Dialog open onOpenChange={(open) => !open && close()}>
			<DialogContent className={settingsDialogContentClass} showCloseButton={false}>
				<div className={settingsDialogHeaderClass}>
					<DialogTitle className="settings-dialog-title">{t("settings.servers.signInTitle", { name: host.name, label: signIn.label })}</DialogTitle>
					<DialogDescription className="text-sm text-settings-muted">{t("settings.servers.signInDescription", { label: signIn.label })}</DialogDescription>
				</div>
				<div className={settingsDialogBodyClass} data-testid="server-sign-in-dialog">
					{failure ? (
						<p className="text-xs text-error" role="alert">
							{failure}
						</p>
					) : status === "succeeded" ? (
						<p className="flex items-center gap-2 text-sm text-foreground" role="status">
							<CircleCheck aria-hidden="true" className="size-icon-sm text-status-ready" />
							{t("settings.servers.signInDone", { name: host.name, label: signIn.label })}
						</p>
					) : (
						<ServerSignInCode operation={current} />
					)}
				</div>
				<div className={settingsDialogFooterClass}>
					{status === "succeeded" ? (
						<Button onClick={close} type="button" variant="primary">
							{t("common.close")}
						</Button>
					) : (
						<>
							<Button onClick={close} type="button" variant="secondary">
								{t("confirm.cancel")}
							</Button>
							{failure ? (
								<Button onClick={() => void start()} type="button" variant="primary">
									{t("settings.servers.signInRetry")}
								</Button>
							) : <OpenServerSignInPage loginUrl={loginUrl} />}
						</>
					)}
				</div>
			</DialogContent>
		</Dialog>
	);
}

/** The live workers this computer has on a server, from the session list. */
async function fetchServerWorkers(hostName: string): Promise<LiveWorker[]> {
	const { data, error } = await apiClient.GET("/api/v1/sessions", { params: { query: { active: true, kind: "worker" } } });
	if (error || !data) throw apiErrorException(error);
	return data.sessions
		.filter((session) => session.workerHost?.name === hostName)
		.map((session) => ({ id: session.id, name: session.displayName && session.displayName !== session.id ? session.displayName : undefined }));
}

/**
 * Forgetting is the way out for a server that is gone for good: offered only
 * while it is unreachable, it drops the server and its workers from this
 * computer without changing anything on it. The daemon checks the server's
 * health again and refuses one that answers, one that rejects this
 * computer's credential, or one with a worker starting.
 */
function ForgetServerDialog({ host, onClose }: { host: WorkerHost; onClose: () => void }) {
	const { t } = useTranslation();
	const queryClient = useQueryClient();
	const [error, setError] = useState<string | null>(null);
	const workers = useQuery({ queryKey: ["worker-host-workers", host.name], queryFn: () => fetchServerWorkers(host.name) });
	const forget = useMutation({
		mutationFn: async () => {
			const { error } = await apiClient.DELETE("/api/v1/worker-hosts/{name}", { params: { path: { name: host.name }, query: { forget: true } } });
			if (error) throw apiErrorException(error);
		},
		onSuccess: async () => {
			await Promise.all([
				queryClient.invalidateQueries({ queryKey: serversQueryKey }),
				queryClient.invalidateQueries({ queryKey: workerPlacementQueryKey }),
				queryClient.invalidateQueries({ queryKey: workspaceQueryKey }),
			]);
			onClose();
		},
		onError: (caught) => setError(caught.message || t("settings.servers.forgetFailed")),
	});
	const busy = forget.isPending;
	const listed = workers.data ?? [];
	return (
		<ConfirmDialog
			open
			onOpenChange={(open) => !open && !busy && onClose()}
			title={t("settings.servers.forgetTitle", { name: host.name })}
			description={t("settings.servers.forgetDescription")}
			confirmLabel={t("settings.servers.forget")}
			destructive
			initialFocus="cancel"
			busy={busy}
			busyLabel={t("settings.servers.forgetting")}
			confirmDisabled={workers.isPending}
			error={error}
			onConfirm={() => {
				setError(null);
				forget.mutate();
			}}
		>
			<div className="grid gap-1.5" data-testid="server-forget-workers">
				{workers.isPending ? (
					<p className="text-xs text-settings-muted">{t("common.loading")}</p>
				) : workers.isError ? (
					<p className="text-xs text-settings-muted">{t("settings.servers.forgetWorkersUnknown")}</p>
				) : listed.length === 0 ? (
					<p className="text-xs text-settings-muted">{t("settings.servers.forgetNoWorkers")}</p>
				) : (
					<>
						<p className="text-xs text-error">{t("settings.servers.forgetWorkers")}</p>
						<ul className="grid gap-1 text-xs">
							{listed.map((worker) => (
								<li key={worker.id}>
									<span className="font-mono">{worker.id}</span>
									{worker.name ? <span className="text-settings-muted">{` · ${worker.name}`}</span> : null}
								</li>
							))}
						</ul>
					</>
				)}
			</div>
		</ConfirmDialog>
	);
}

type FieldProps = { id: string; "aria-invalid"?: true; "aria-describedby"?: string };

function Field({ label, hint, error, children }: { label: string; hint?: string; error?: string; children: (props: FieldProps) => ReactNode }) {
	const id = useId();
	const hintId = `${id}-hint`;
	const errorId = `${id}-error`;
	const describedBy = [error ? errorId : null, hint ? hintId : null].filter(Boolean).join(" ");
	return (
		<div className="grid gap-1.5">
			<Label className="text-xs font-normal text-muted-foreground" htmlFor={id}>
				{label}
			</Label>
			{children({ id, ...(error ? { "aria-invalid": true as const } : {}), ...(describedBy ? { "aria-describedby": describedBy } : {}) })}
			{error ? <span className="text-xs text-error" id={errorId} role="alert">{error}</span> : null}
			{hint ? <span className="text-xs text-muted-foreground" id={hintId}>{hint}</span> : null}
		</div>
	);
}
