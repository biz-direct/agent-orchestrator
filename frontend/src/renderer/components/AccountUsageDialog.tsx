import { useTranslation } from "react-i18next";
import { accountLabel, formatUsageReset, type AccountUsageChoice, type AccountUsageRefusal } from "../lib/account-usage-refusal";
import { useAccountUsagePromptStore } from "../stores/account-usage-prompt-store";
import { ConfirmDialog } from "./ConfirmDialog";

/**
 * Asks what to do when a start or restore was refused because its account has
 * no usage left: start on an account with usage (the main action), start
 * anyway, or cancel. Mounted once in the shell.
 */
export function AccountUsageDialog() {
	const prompt = useAccountUsagePromptStore((s) => s.prompt);
	const answer = useAccountUsagePromptStore((s) => s.answer);
	return <AccountUsageDialogView refusal={prompt?.refusal} onAnswer={answer} />;
}

export function AccountUsageDialogView({ refusal, onAnswer, now }: {
	refusal: AccountUsageRefusal | undefined;
	onAnswer: (choice: AccountUsageChoice) => void;
	now?: Date;
}) {
	const { t, i18n } = useTranslation();
	if (!refusal) return null;
	const account = accountLabel(refusal.account);
	const reset = formatUsageReset(refusal.account.resetsAt, i18n.language, now);
	const best = refusal.allExhausted ? undefined : refusal.alternatives[0];
	const earliest = refusal.earliestReset;
	const earliestAt = formatUsageReset(earliest?.resetsAt, i18n.language, now);

	let description: string;
	if (refusal.allExhausted) {
		description = earliest && earliestAt
			? t("accountUsage.allUsedUp", { agent: refusal.agent, time: earliestAt, account: accountLabel(earliest) })
			: t("accountUsage.allUsedUpNoReset", { agent: refusal.agent });
	} else if (reset) {
		description = refusal.account.window
			? t("accountUsage.resets", { window: windowName(refusal.account.window, i18n.language), time: reset })
			: t("accountUsage.resetsAt", { time: reset });
	} else {
		description = t("accountUsage.noUsage");
	}
	if (refusal.server) description = `${description} ${t("accountUsage.onServer", { server: refusal.server })}`;

	const switchLabel = best
		? best.remainingPercent !== undefined
			? t("accountUsage.startOnWithLeft", { account: accountLabel(best), percent: Math.round(best.remainingPercent) })
			: t("accountUsage.startOn", { account: accountLabel(best) })
		: "";

	return (
		<ConfirmDialog
			open
			title={t("accountUsage.title", { account })}
			description={description}
			confirmLabel={best ? switchLabel : t("accountUsage.startAnyway")}
			secondaryAction={best ? { label: t("accountUsage.startAnyway"), onClick: () => onAnswer({ kind: "anyway" }) } : undefined}
			// With every account used up, a start makes a worker that cannot run
			// until the reset: Start anyway is not highlighted, and Cancel holds
			// the focus, so Enter cancels.
			initialFocus={best ? "confirm" : "cancel"}
			confirmSecondary={!best}
			onConfirm={() => onAnswer(best
				? { kind: "switch", accountId: best.accountId, ...(refusal.server ? { server: refusal.server } : {}) }
				: { kind: "anyway" })}
			onOpenChange={(open) => { if (!open) onAnswer({ kind: "cancel" }); }}
		/>
	);
}

/**
 * A window's label as a common noun mid-sentence ("weekly"), except in German,
 * which capitalizes nouns.
 */
export function windowName(label: string, locale: string): string {
	if (locale.toLowerCase().startsWith("de")) return label;
	return label.charAt(0).toLocaleLowerCase(locale) + label.slice(1);
}
