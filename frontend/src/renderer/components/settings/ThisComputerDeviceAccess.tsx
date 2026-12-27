import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { Check, KeyRound, Laptop, Link, Network, ShieldCheck, Smartphone, Trash2, Users } from "@/components/app-icons";
import { useStayAwake } from "../../hooks/useStayAwake";
import { apiClient } from "../../lib/api-client";
import { apiErrorException } from "../../lib/api-error-exception";
import { aoBridge } from "../../lib/bridge";
import { fetchPairingCode, type PairingCode } from "../../lib/mobile-pairing-code";
import { buildPairingOffer, endpointUrl, PAIRING_LINK_BASE, pairingCodeUrl, type PairingEndpoint } from "../../lib/pairing-payload";
import { CopyButton } from "../chat/CopyButton";
import { ConfirmDialog } from "../ConfirmDialog";
import { lastSeenTime, timeAgo } from "../FooterDevicesMenu";
import { Button } from "../ui/button";
import { Switch } from "../ui/switch";
import { fetchMobileStatus, KeepAwakeRow, mobileStatusQueryKey, mobileStatusRefetchInterval } from "./ConnectMobileContent";
import { fetchDevices, isPhone, mobileDevicesQueryKey, type MobileDevice } from "./MobileDevicesSection";
import { SettingsRow } from "./SettingsRow";
import { SettingsSection } from "./SettingsSection";
import { StartAtLoginRow } from "./StartAtLoginRow";
import { UseTailscaleRow } from "./UseTailscaleSection";

/**
 * This computer's access controls with no account: the LAN Listener, its
 * addresses, one-time pairing codes and the devices that paired. Turning
 * access on starts the listener only; it opens no public address.
 */
export function ThisComputerDeviceAccess() {
	const { t } = useTranslation();
	const queryClient = useQueryClient();
	const status = useQuery({
		queryKey: mobileStatusQueryKey,
		queryFn: fetchMobileStatus,
		refetchInterval: (query) => mobileStatusRefetchInterval(query.state.data),
	});
	const devices = useQuery({ queryKey: mobileDevicesQueryKey, queryFn: fetchDevices, refetchInterval: 5000 });
	const stayAwake = useStayAwake(true);
	const [code, setCode] = useState<(PairingCode & { pairedBefore: string[]; used: boolean }) | null>(null);
	const [now, setNow] = useState(() => Date.now());
	const [confirming, setConfirming] = useState<MobileDevice | "all" | null>(null);
	const [confirmingOnlyPaired, setConfirmingOnlyPaired] = useState(false);
	const [linkCopied, setLinkCopied] = useState(false);
	const linkCopiedTimer = useRef<ReturnType<typeof setTimeout>>(undefined);
	const name = useQuery({ queryKey: ["remotes-computer-name"], queryFn: () => aoBridge.remotes.computerName().catch(() => ""), staleTime: Infinity });

	const current = status.data;
	const on = current?.enabled === true;

	useEffect(() => {
		if (!code) return;
		const timer = setInterval(() => setNow(Date.now()), 30_000);
		return () => clearInterval(timer);
	}, [code]);

	useEffect(() => () => clearTimeout(linkCopiedTimer.current), []);

	useEffect(() => {
		if (code && !code.used && devices.data?.some((device) => !code.pairedBefore.includes(device.id))) setCode({ ...code, used: true });
	}, [code, devices.data]);

	const refresh = () =>
		Promise.all([
			queryClient.invalidateQueries({ queryKey: mobileStatusQueryKey }),
			queryClient.invalidateQueries({ queryKey: mobileDevicesQueryKey }),
		]);

	const access = useMutation({
		mutationFn: async (next: boolean) => {
			if (next) {
				const started = await apiClient.POST("/api/v1/mobile/enable-lan-only");
				if (started.error) throw apiErrorException(started.error);
				return;
			}
			const stopped = await apiClient.POST("/api/v1/mobile/disable");
			// Disable can report an error after the listener has already stopped.
			if (stopped.error && (await fetchMobileStatus()).enabled) throw apiErrorException(stopped.error);
			setCode(null);
		},
		onSettled: refresh,
	});

	const newCode = useMutation({
		mutationFn: async () => {
			const [next, paired] = await Promise.all([fetchPairingCode(), fetchDevices()]);
			return { ...next, pairedBefore: paired.map((device) => device.id), used: false };
		},
		onSuccess: (next) => {
			setNow(Date.now());
			setCode(next);
		},
	});

	const revoke = useMutation({
		mutationFn: async (target: MobileDevice | "all") => {
			const { error } =
				target === "all"
					? await apiClient.POST("/api/v1/mobile/regenerate")
					: await apiClient.DELETE("/api/v1/mobile/devices/{id}", { params: { path: { id: target.id } } });
			if (error) throw apiErrorException(error);
			if (target === "all") setCode(null);
		},
		onSuccess: () => setConfirming(null),
		onSettled: refresh,
	});

	const onlyPaired = useMutation({
		mutationFn: async (enabled: boolean) => {
			const { error } = await apiClient.POST("/api/v1/mobile/require-device-credentials", { body: { enabled } });
			if (error) throw apiErrorException(error);
		},
		onSuccess: () => setConfirmingOnlyPaired(false),
		onSettled: refresh,
	});

	const deviceName = (device: MobileDevice) => (device.kind === "account" ? t("mobile.devices.account") : device.deviceName || t("mobile.devices.unnamed"));
	const deviceKind = (device: MobileDevice) => (device.kind === "account" ? t("mobile.devices.accountDescription") : isPhone(device) ? t("remote.deviceAccess.kindPhone") : t("remote.deviceAccess.kindComputer"));
	const deviceSeen = (device: MobileDevice) => {
		if (device.live) return t("devices.connected");
		const seen = lastSeenTime(device.lastSeenAt);
		return seen === null ? t("devices.notConnected") : t("devices.lastSeen", { time: timeAgo(seen, t) });
	};

	const endpoints = (current?.endpoints ?? []) as PairingEndpoint[];
	const listed = devices.data ?? [];
	const codeUsed = code?.used === true;
	const codeLive = code !== null && !codeUsed && now < code.expiresAt;
	const canCopyLink = codeLive && Boolean(current?.hostId) && endpoints.length > 0;
	const copyLink = () => {
		if (!code || !current?.hostId) return;
		const link = pairingCodeUrl(
			buildPairingOffer({ endpoints, password: code.code, hostId: current.hostId, name: name.data ?? "", platform: "" }),
			PAIRING_LINK_BASE,
		);
		void aoBridge.clipboard.writeText(link).then(() => {
			setLinkCopied(true);
			clearTimeout(linkCopiedTimer.current);
			linkCopiedTimer.current = setTimeout(() => setLinkCopied(false), 1400);
		}, () => undefined);
	};
	const accessError = access.error instanceof Error ? access.error.message || t("remote.deviceAccess.failed") : "";
	const loadError = status.error instanceof Error ? status.error.message : "";
	const confirmingName = confirming && confirming !== "all" ? deviceName(confirming) : "";
	const onPassword = listed.filter((device) => device.kind === "password");
	const passwordLastUsed = lastSeenTime(current?.passwordLastUsedAt ?? "");
	const onlyPairedOn = current?.requireDeviceCredentials === true;
	const onlyPairedError = onlyPaired.error instanceof Error ? onlyPaired.error.message || t("remote.onlyPaired.failed") : null;
	const kindLabel = (kind: string) =>
		kind === "tailscale" ? t("remote.deviceAccess.viaTailscale") : kind === "tunnel" ? t("remote.deviceAccess.viaTunnel") : t("remote.deviceAccess.viaNetwork");

	return (
		<>
			<SettingsSection title={t("remote.thisComputer")} grouped>
				<SettingsRow
					label={t("remote.shareThisComputer")}
					description={
						<>
							<span className="block" role="status">
								{access.isPending && access.variables ? t("remote.shareThisComputerStarting") : on ? t("remote.deviceAccess.on") : t("remote.deviceAccess.description")}
							</span>
							{accessError || loadError ? <span className="mt-1 block text-error" role="alert">{accessError || loadError}</span> : null}
						</>
					}
				>
					<Switch
						aria-label={t("remote.shareThisComputer")}
						checked={access.isPending ? access.variables : on}
						disabled={current === undefined || access.isPending}
						onCheckedChange={(next) => access.mutate(next)}
					/>
				</SettingsRow>
				{on ? (
					<SettingsRow
						icon={Network}
						label={t("mobile.address")}
						description={
							endpoints.length === 0 ? (
								<span role="status">{t("remote.deviceAccess.noAddress")}</span>
							) : (
								<>
									<span className="block">{t("remote.deviceAccess.addressHelp")}</span>
									{endpoints.map((endpoint) => {
										const url = endpointUrl(endpoint);
										return (
											<span key={`${endpoint.kind}:${url}`} className="mt-1 flex items-center gap-1">
												<span>{kindLabel(endpoint.kind)}</span>
												<span className="min-w-0 truncate font-mono text-settings-label" data-testid="this-computer-address">{url}</span>
												<CopyButton compact size="icon-xs" text={url} label={t("mobile.copyAddress")} copiedLabel={t("mobile.addressCopied")} />
											</span>
										);
									})}
								</>
							)
						}
					/>
				) : null}
				{on ? (
					<SettingsRow
						icon={KeyRound}
						label={t("mobile.pairingCode")}
						description={
							<>
								{codeLive ? (
									<span className="flex items-center gap-1">
										<span className="font-mono text-settings-label" data-testid="this-computer-pairing-code">{code.code}</span>
										<CopyButton compact size="icon-xs" text={code.code} label={t("mobile.copyPairingCode")} copiedLabel={t("mobile.pairingCodeCopied")} />
									</span>
								) : null}
								<span className="block" role="status">
									{codeLive
										? t("remote.deviceAccess.codeExpires", { time: new Date(code.expiresAt).toLocaleTimeString([], { hour: "numeric", minute: "2-digit" }) })
										: codeUsed
											? t("remote.deviceAccess.codeUsed")
											: code
												? t("remote.deviceAccess.codeExpired")
												: t("remote.deviceAccess.codeHelp")}
								</span>
								{newCode.error ? <span className="mt-1 block text-error" role="alert">{t("remote.deviceAccess.codeFailed")}</span> : null}
							</>
						}
					>
						<div className="flex items-center gap-1">
							{canCopyLink ? (
								<Button onClick={copyLink} size="sm" type="button" variant="quiet">
									{linkCopied ? <Check aria-hidden="true" className="size-icon-xs text-success" /> : <Link aria-hidden="true" className="size-icon-xs" />}
									{linkCopied ? t("remote.pairingLink.copied") : t("remote.pairingLink.copy")}
								</Button>
							) : null}
							<Button loading={newCode.isPending} onClick={() => newCode.mutate()} size="sm" type="button" variant="quiet">
								{t("remote.deviceAccess.newCode")}
							</Button>
						</div>
					</SettingsRow>
				) : null}
				<SettingsRow
					icon={ShieldCheck}
					label={t("remote.onlyPaired.label")}
					description={
						<>
							<span className="block">{onlyPairedOn ? t("remote.onlyPaired.on") : t("remote.onlyPaired.off")}</span>
							{onlyPairedError && !confirmingOnlyPaired ? <span className="mt-1 block text-error" role="alert">{onlyPairedError}</span> : null}
						</>
					}
				>
					<Switch
						aria-label={t("remote.onlyPaired.label")}
						checked={onlyPaired.isPending ? onlyPaired.variables : onlyPairedOn}
						disabled={current === undefined || devices.data === undefined || onlyPaired.isPending}
						onCheckedChange={(next) => {
							onlyPaired.reset();
							if (next) setConfirmingOnlyPaired(true);
							else onlyPaired.mutate(false);
						}}
					/>
				</SettingsRow>
				<UseTailscaleRow />
				{current?.keepAwake?.supported ? (
					<KeepAwakeRow
						keepAwake={{ ...current.keepAwake, enabled: stayAwake.on, lidClosed: stayAwake.lidOn }}
						disabled={access.isPending || !stayAwake.supported}
						confirming={stayAwake.busy}
						onCheckedChange={(next) => {
							if (next) stayAwake.setLid(true);
							else stayAwake.set(false, true);
						}}
					/>
				) : null}
				<StartAtLoginRow />
			</SettingsSection>

			<SettingsSection title={t("mobile.devices.title")} grouped>
				{devices.isLoading ? <div className="settings-row-bar text-sm text-settings-muted" role="status">{t("mobile.devices.loading")}</div> : null}
				{devices.error instanceof Error ? <div className="settings-row-bar text-sm text-error" role="alert">{devices.error.message}</div> : null}
				{!devices.isLoading && !devices.error && listed.length === 0 ? <div className="settings-row-bar text-sm text-settings-muted">{t("mobile.devices.empty")}</div> : null}
				{listed.length > 0 ? (
					<div role="list" className="divide-y divide-border">
						{listed.map((device) => (
							<SettingsRow
								key={device.id}
								role="listitem"
								icon={device.kind === "account" ? Users : isPhone(device) ? Smartphone : Laptop}
								label={deviceName(device)}
								description={
									<>
										<span className="block">{`${deviceKind(device)} · ${deviceSeen(device)}`}</span>
										{device.kind === "password" ? <span className="block">{t("mobile.devices.passwordDescription")}</span> : null}
									</>
								}
							>
								<Button
									aria-label={t("mobile.devices.removeAria", { name: deviceName(device) })}
									disabled={revoke.isPending}
									onClick={() => {
										revoke.reset();
										setConfirming(device);
									}}
									size="icon-sm"
									type="button"
									variant="destructive-ghost"
								>
									<Trash2 aria-hidden="true" className="size-icon-md" />
								</Button>
							</SettingsRow>
						))}
					</div>
				) : null}
				{on ? (
					<SettingsRow label={t("mobile.regenerate")} description={t("remote.deviceAccess.revokeAllDescription")}>
						<Button
							disabled={revoke.isPending}
							onClick={() => {
								revoke.reset();
								setConfirming("all");
							}}
							size="sm"
							type="button"
							variant="destructive-ghost"
						>
							{t("remote.deviceAccess.revokeAll")}
						</Button>
					</SettingsRow>
				) : null}
			</SettingsSection>

			<ConfirmDialog
				busy={revoke.isPending}
				confirmLabel={confirming === "all" ? t("remote.deviceAccess.revokeAll") : t("shell.remove")}
				description={
					confirming === "all"
						? t("remote.deviceAccess.revokeAllConfirm")
						: confirming?.kind === "password"
							? t("mobile.devices.passwordDescription")
							: confirming?.kind === "account"
								? t("mobile.devices.accountDescription")
								: t("remote.deviceAccess.removeConfirm", { name: confirmingName })
				}
				destructive
				error={revoke.error instanceof Error ? revoke.error.message || t("remote.deviceAccess.failed") : null}
				onConfirm={() => {
					if (confirming) revoke.mutate(confirming);
				}}
				onOpenChange={(open) => {
					if (!open && !revoke.isPending) setConfirming(null);
				}}
				open={confirming !== null}
				title={confirming === "all" ? t("remote.deviceAccess.revokeAllTitle") : t("remote.deviceAccess.removeTitle", { name: confirmingName })}
			/>
			<ConfirmDialog
				busy={onlyPaired.isPending}
				confirmLabel={t("remote.onlyPaired.confirm")}
				description={
					<>
						<span className="block" data-testid="only-paired-cut-off">
							{onPassword.length > 0
								? t("remote.onlyPaired.confirmCutOff", { names: onPassword.map(deviceName).join(", ") })
								: t("remote.onlyPaired.confirmNone")}
						</span>
						{passwordLastUsed !== null ? <span className="mt-2 block">{t("remote.onlyPaired.passwordLastUsed", { time: timeAgo(passwordLastUsed, t) })}</span> : null}
						<span className="mt-2 block">{t("remote.onlyPaired.servers")}</span>
					</>
				}
				error={onlyPairedError}
				onConfirm={() => onlyPaired.mutate(true)}
				onOpenChange={(open) => {
					if (!open && !onlyPaired.isPending) setConfirmingOnlyPaired(false);
				}}
				open={confirmingOnlyPaired}
				title={t("remote.onlyPaired.confirmTitle")}
			/>
		</>
	);
}
