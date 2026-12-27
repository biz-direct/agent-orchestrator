import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import { LogIn } from "@/components/app-icons";
import type { StartAtLoginView } from "../../../shared/start-at-login";
import { aoBridge } from "../../lib/bridge";
import { Switch } from "../ui/switch";
import { SettingsRow } from "./SettingsRow";

const startAtLoginQueryKey = ["start-at-login"] as const;

/** Installs or removes the per-user service that starts the daemon at login; shows only what the service manager reports. */
export function StartAtLoginRow() {
	const { t } = useTranslation();
	const queryClient = useQueryClient();
	const view = useQuery({ queryKey: startAtLoginQueryKey, queryFn: () => aoBridge.startAtLogin.get() });
	const change = useMutation({
		mutationFn: (on: boolean) => aoBridge.startAtLogin.set(on),
		onSuccess: (next) => queryClient.setQueryData<StartAtLoginView>(startAtLoginQueryKey, next),
	});

	const current = view.data;
	if (!current || current.state === "unsupported") return null;
	const installed = current.state === "installed" || (current.state === "failed" && current.installed);
	let problem = "";
	if (change.error) problem = t("remote.startAtLogin.failed");
	else if (current.state === "failed") {
		problem =
			current.problem === "command"
				? t("remote.startAtLogin.commandFailed", { detail: current.detail ?? "" })
				: current.problem === "conflict"
					? t("remote.startAtLogin.conflict", { path: current.detail ?? "" })
					: t(`remote.startAtLogin.${current.problem}`);
	}

	return (
		<SettingsRow
			icon={LogIn}
			label={t("remote.startAtLogin.label")}
			description={
				<>
					<span className="block" role="status">
						{change.isPending ? t(change.variables ? "remote.startAtLogin.turningOn" : "remote.startAtLogin.turningOff") : t("remote.startAtLogin.description")}
					</span>
					<span className="mt-1 block">{t("remote.startAtLogin.restartHelp")}</span>
					{problem ? <span className="mt-1 block text-error" role="alert">{problem}</span> : null}
				</>
			}
		>
			<Switch
				aria-label={t("remote.startAtLogin.label")}
				checked={change.isPending ? change.variables : installed}
				disabled={change.isPending}
				onCheckedChange={(next) => change.mutate(next)}
			/>
		</SettingsRow>
	);
}
