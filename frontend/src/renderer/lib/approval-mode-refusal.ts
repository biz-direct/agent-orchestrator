import { appI18n } from "../i18n";

/**
 * A workflow step or crew role on another agent than its task starts with no
 * more approvals than the task. When its agent has no mode that asks as
 * often, the daemon refuses before anything starts; this words that refusal
 * from its code and details in the app's language.
 */
const REFUSAL_CODES = new Set(["PIPELINE_STAGE_APPROVAL_MODE", "CREW_ROLE_APPROVAL_MODE"]);

function modeLabel(mode: unknown): string {
	switch (mode) {
		case "accept-edits":
			return appI18n.t("settings.project.permissionAcceptEdits");
		case "auto":
			return appI18n.t("settings.project.permissionAuto");
		case "bypass-permissions":
			return appI18n.t("settings.project.permissionBypass");
		default:
			return appI18n.t("errors.approvalMode.askEveryAction");
	}
}

/** The refusal in the app's words; undefined for any other error. */
export function approvalModeRefusalMessage(code: unknown, details: unknown): string | undefined {
	if (typeof code !== "string" || !REFUSAL_CODES.has(code)) return undefined;
	if (!details || typeof details !== "object" || Array.isArray(details)) return undefined;
	const d = details as Record<string, unknown>;
	const text = (key: string) => (typeof d[key] === "string" ? (d[key] as string) : "");
	if (!text("name") || !text("agent") || !text("ownerAgent")) return undefined;
	const values = {
		name: text("name"),
		agent: text("agent"),
		ownerAgent: text("ownerAgent"),
		ownerMode: modeLabel(d.ownerMode),
		neededMode: modeLabel(d.neededMode),
	};
	return text("kind") === "role" ? appI18n.t("errors.approvalMode.role", values) : appI18n.t("errors.approvalMode.step", values);
}
