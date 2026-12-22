import { useMutation, useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query";
import { useId, useState } from "react";
import { useTranslation } from "react-i18next";
import type { components } from "../../../api/schema";
import { agentAccountLabel, agentAccountPerToken, useAgentAccounts } from "../../hooks/useAgentAccounts";
import { apiClient, apiErrorCode } from "../../lib/api-client";
import { apiErrorException } from "../../lib/api-error-exception";
import { ConfirmDialog } from "../ConfirmDialog";
import { Button } from "../ui/button";
import { Dialog, DialogContent, DialogDescription, DialogTitle, settingsDialogBodyClass, settingsDialogContentClass, settingsDialogFooterClass, settingsDialogHeaderClass } from "../ui/dialog";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "../ui/select";
import { AddAccountToServersDialog } from "./AddAccountToServersDialog";

type Account = components["schemas"]["WorkerHostCodexAccount"];
type Server = Pick<components["schemas"]["WorkerHostView"], "name" | "hostId" | "state">;
const accountsPath = "/api/v1/worker-hosts/{name}/accounts";
const accountPath = "/api/v1/worker-hosts/{name}/accounts/{accountId}";
const accountsKey = (host: Server) => ["worker-host-codex-accounts", host.name, host.hostId] as const;
const canListAccounts = (host: Server) => host.state !== "unreachable" && host.state !== "unknown";

async function fetchAccounts(name: string, signal: AbortSignal, refresh = false) {
	const { data, error } = await apiClient.GET(accountsPath, { params: { path: { name }, query: refresh ? { refresh } : undefined }, signal });
	if (error || !data) throw apiErrorException(error);
	return data.accounts ?? [];
}

export async function refreshServerCodexAccounts(client: QueryClient, host: Server) {
	const queryKey = accountsKey(host);
	await client.cancelQueries({ queryKey });
	if (!canListAccounts(host)) return;
	await client.fetchQuery({ queryKey, queryFn: ({ signal }) => fetchAccounts(host.name, signal, true), retry: false }).catch(() => undefined);
}

function outOfUsage(accounts: Account[]) {
	if (accounts.some((account) => account.loggedIn &&
		(agentAccountPerToken(account) || (account.device && !account.signedIn)))) return false;
	const signedIn = accounts.filter((account) => !agentAccountPerToken(account) && account.signedIn);
	const now = Date.now();
	return signedIn.length > 0 && signedIn.every((account) => account.limits?.windows?.some(
		(window) => window.id.startsWith("codex:") && window.usedPercent >= 100 && (!window.resetsAt || Date.parse(window.resetsAt) > now),
	));
}

export function ServerCodexAccounts({ host, refreshing }: { host: Server; refreshing: boolean }) {
	const { t, i18n } = useTranslation();
	const titleId = useId();
	const client = useQueryClient();
	const queryKey = accountsKey(host);
	const accounts = useQuery({
		queryKey,
		queryFn: ({ signal }) => fetchAccounts(host.name, signal),
		enabled: canListAccounts(host),
		refetchInterval: 60_000,
		retry: false,
	});
	const [removing, setRemoving] = useState<Account>();
	const [addTrigger, setAddTrigger] = useState<HTMLButtonElement>();
	const [adding, setAdding] = useState<{ account: string; label: string }>();
	const change = useMutation({
		mutationFn: async ({ accountId, remove }: { accountId: string; remove?: boolean }) => {
			const params = { path: { name: host.name, accountId } };
			const { error } = remove ? await apiClient.DELETE(accountPath, { params }) : await apiClient.POST(`${accountPath}/default`, { params });
			if (error) throw apiErrorException(error);
		},
		onSuccess: async () => {
			setRemoving(undefined);
			await client.invalidateQueries({ queryKey });
		},
	});
	const errorCode = apiErrorCode(accounts.error?.cause ?? change.error?.cause);
	const errorText = errorCode === "WORKER_HOST_NEEDS_UPDATE" ? t("settings.serverAccountAdd.needsUpdate")
		: errorCode === "WORKER_HOST_UNREACHABLE" ? t("settings.serverAccountAdd.unreachable")
		: errorCode === "AGENT_ACCOUNT_IN_USE" ? t("settings.serverCodexAccounts.inUse")
		: change.isError ? t("settings.serverCodexAccounts.changeFailed") : t("settings.serverCodexAccounts.loadFailed");

	if (!canListAccounts(host)) return null;
	const rows = !accounts.isError && !refreshing ? accounts.data : undefined;
	const percent = new Intl.NumberFormat(i18n.resolvedLanguage, { style: "percent", maximumFractionDigits: 1 });
	const cliLogin = t("settings.agentAccounts.cliLoginOf", { provider: "Codex" });
	const title = (account: Account) => [
		account.name || account.email || (account.device ? cliLogin : account.id), account.orgName,
	].filter(Boolean).join(" · ");
	const displayName = (account: Account) => rows?.some((peer) => peer.id !== account.id && title(peer) === title(account))
		? `${title(account)} · ${account.id}` : title(account);
	const accountStatus = (account: Account) => {
		if (account.kind === "api_key") {
			return [t("settings.agentAccounts.apiKeyBadge"), account.loggedIn
				? t("settings.agentAccounts.apiKeyBilled") : t("settings.agentAccounts.apiKeyMissing")].join(" · ");
		}
		if (account.loggedIn && (agentAccountPerToken(account) || (account.device && !account.signedIn))) {
			return t("settings.agentAccounts.apiKeyBilled");
		}
		return account.signedIn ? t("settings.serverCodexAccounts.signedIn") : t("settings.agentAccounts.signedOut");
	};
	return (
		<section aria-labelledby={titleId} className="settings-content-row pb-2">
			<h3 id={titleId} className="text-control font-medium text-foreground">{t("settings.serverCodexAccounts.title")}</h3>
			{(accounts.isError || (change.isError && !removing)) && <p role="alert" className="mt-1 text-xs text-error">{errorText}</p>}
			{(accounts.isPending || refreshing) && !accounts.isError && <p role="status" className="mt-1 text-xs text-muted-foreground">{t("common.loading")}</p>}
			{rows?.length === 0 && <p className="mt-1 text-xs text-muted-foreground">{t("settings.serverCodexAccounts.empty")}</p>}
			{rows && outOfUsage(rows) && (
				<div className="flex flex-wrap items-center gap-2 py-1">
					<p role="status" className="text-control text-foreground">{t("settings.serverCodexAccounts.exhausted")}</p>
					<Button type="button" size="sm" variant="secondary" onClick={(event) => setAddTrigger(event.currentTarget)}>{t("settings.serverCodexAccounts.add")}</Button>
				</div>
			)}
			{rows && rows.length > 0 && (
				<ul className="divide-y divide-border">
					{rows.map((account) => (
						<li key={account.id} className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1 py-2">
							<div className="min-w-0">
								<p className="break-words text-control text-foreground">{displayName(account)}</p>
								<p className="break-words text-xs text-muted-foreground">
									{account.name && account.email && <>{account.email}{" · "}</>}
									{account.device && (account.name || account.email) && <>{cliLogin}{" · "}</>}
									{accountStatus(account)}
									{account.default && <>{" · "}{t("settings.agentAccounts.default")}</>}
								</p>
								{account.signedIn && !agentAccountPerToken(account) && (
									<p className="text-xs tabular-nums text-muted-foreground">
										{account.limits?.windows?.length ? account.limits.windows.map((window) => t("settings.serverCodexAccounts.remaining", {
											label: window.label, value: percent.format(Math.min(100, Math.max(0, 100 - window.usedPercent)) / 100),
										})).join(" · ") : t("settings.serverCodexAccounts.noReading")}
									</p>
								)}
							</div>
							<div className="flex flex-wrap gap-1">
								{!account.default && <Button size="sm" type="button" variant="quiet" disabled={change.isPending}
									aria-label={t("settings.serverCodexAccounts.defaultLabel", { account: displayName(account) })}
									onClick={() => change.mutate({ accountId: account.id })}>{t("settings.agentAccounts.makeDefault")}</Button>}
								{!account.device && <Button size="sm" type="button" variant="destructive-ghost" disabled={change.isPending}
									aria-label={t("settings.serverCodexAccounts.removeLabel", { account: displayName(account) })}
									onClick={() => { change.reset(); setRemoving(account); }}>{t("settings.servers.remove")}</Button>}
							</div>
						</li>
					))}
				</ul>
			)}
			<ConfirmDialog
				open={Boolean(removing)}
				title={t("settings.serverCodexAccounts.removeTitle", { account: removing ? displayName(removing) : "" })}
				description={t("settings.serverCodexAccounts.removeDescription", { server: host.name })}
				confirmLabel={t("settings.agentAccounts.remove")}
				destructive
				initialFocus="cancel"
				busy={change.isPending}
				error={change.isError && removing ? errorText : undefined}
				onOpenChange={(open) => { if (!open) { setRemoving(undefined); change.reset(); } }}
				onConfirm={() => { if (removing) change.mutate({ accountId: removing.id, remove: true }); }}
			/>
			{addTrigger && (adding ? (
				<AddAccountToServersDialog {...adding} hosts={[host.name]} initialSelected={[host.name]} trigger={addTrigger} onClose={() => {
					setAdding(undefined);
					setAddTrigger(undefined);
					void client.invalidateQueries({ queryKey });
				}} />
			) : (
				<ChooseServerCodexAccount server={host.name} trigger={addTrigger} onClose={() => setAddTrigger(undefined)} onChoose={setAdding} />
			))}
		</section>
	);
}

function ChooseServerCodexAccount({ server, trigger, onClose, onChoose }: {
	server: string;
	trigger: HTMLButtonElement;
	onClose: () => void;
	onChoose: (selected: { account: string; label: string }) => void;
}) {
	const { t } = useTranslation();
	const local = useAgentAccounts();
	const [id, setId] = useState("");
	const candidates = local.data?.filter((account) => account.provider === "codex" && !account.device && !agentAccountPerToken(account) && account.email?.trim()) ?? [];
	const selected = candidates.find((account) => account.id === id);
	return (
		<Dialog open onOpenChange={(open) => { if (!open) onClose(); }}>
			<DialogContent showCloseButton={false} className={settingsDialogContentClass} onCloseAutoFocus={(event) => {
				event.preventDefault();
				trigger.focus();
			}}>
				<div className={settingsDialogHeaderClass}>
					<DialogTitle className="settings-dialog-title">{t("settings.serverCodexAccounts.addTitle", { server })}</DialogTitle>
					<DialogDescription>{t("settings.serverCodexAccounts.choose")}</DialogDescription>
				</div>
				<div className={settingsDialogBodyClass}>
					{local.isPending ? <p role="status" className="text-control text-muted-foreground">{t("common.loading")}</p>
						: local.isError ? <p role="alert" className="text-control text-error">{t("settings.serverCodexAccounts.loadFailed")}</p>
						: candidates.length === 0 ? <p className="text-control text-muted-foreground">{t("settings.serverCodexAccounts.noSaved")}</p>
						: <Select value={id} onValueChange={setId}>
							<SelectTrigger aria-label={t("settings.serverCodexAccounts.choose")}>
								<SelectValue placeholder={t("settings.serverCodexAccounts.choose")} />
							</SelectTrigger>
							<SelectContent>{candidates.map((account) => <SelectItem key={account.id} value={account.id}>{agentAccountLabel(account, candidates, t)}</SelectItem>)}</SelectContent>
						</Select>}
				</div>
				<div className={settingsDialogFooterClass}>
					<Button type="button" variant="secondary" onClick={onClose}>{t("confirm.cancel")}</Button>
					<Button type="button" disabled={!selected || local.isError} onClick={() => {
						if (selected) onChoose({ account: selected.id, label: agentAccountLabel(selected, candidates, t) });
					}}>{t("settings.serverCodexAccounts.continue")}</Button>
				</div>
			</DialogContent>
		</Dialog>
	);
}
