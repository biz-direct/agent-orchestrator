import { ExternalLink, LoaderCircle } from "@/components/app-icons";
import { useEffect, useRef } from "react";
import { useTranslation } from "react-i18next";
import { aoBridge } from "../../lib/bridge";
import { CopyButton } from "../chat/CopyButton";
import { Button } from "../ui/button";

export const SERVER_SIGN_IN_POLL_MS = 2_000;

const codexDevicePage = "https://auth.openai.com/codex/device";

function openDevicePage() {
	void aoBridge.app.openExternal(codexDevicePage).catch(() => undefined);
}

export function ServerSignInCode({ operation }: { operation?: { id: string; loginUrl?: string; deviceCode?: string } | null }) {
	const { t } = useTranslation();
	const openedFor = useRef<string | null>(null);
	const id = operation?.id;
	const hasPage = operation?.loginUrl === codexDevicePage;
	useEffect(() => {
		if (!id || !hasPage || openedFor.current === id) return;
		openedFor.current = id;
		openDevicePage();
	}, [id, hasPage]);

	return operation?.deviceCode ? (
		<div className="grid gap-2">
			<span className="flex items-center gap-2">
				<code aria-label={t("settings.harness.loginUi.deviceCode")} className="font-mono text-subtitle font-medium tracking-wide text-foreground" data-testid="server-sign-in-code">
					{operation.deviceCode}
				</code>
				<CopyButton text={operation.deviceCode} label={t("settings.harness.loginUi.copyCode")} copiedLabel={t("settings.servers.copied")} compact />
			</span>
			<p className="text-xs text-muted-foreground" role="status">{t("settings.harness.loginUi.waitingForCode")}</p>
		</div>
	) : (
		<p className="flex items-center gap-2 text-control text-muted-foreground" role="status">
			<LoaderCircle aria-hidden="true" className="size-icon-sm animate-spin" />
			{t("settings.servers.signInStarting")}
		</p>
	);
}

export function OpenServerSignInPage({ loginUrl }: { loginUrl?: string }) {
	const { t } = useTranslation();
	if (loginUrl !== codexDevicePage) return null;
	return (
		<Button onClick={openDevicePage} type="button" variant="primary">
			<ExternalLink aria-hidden="true" className="size-icon-sm" />
			{t("settings.harness.loginUi.openBrowser")}
		</Button>
	);
}
