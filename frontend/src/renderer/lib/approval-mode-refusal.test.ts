import { expect, it } from "vitest";
import { appI18n } from "../i18n/instance";
import { apiErrorMessage } from "./api-client";
import { approvalModeRefusalMessage } from "./approval-mode-refusal";

const details = { kind: "step", name: "test", agent: "Codex", ownerAgent: "Claude Code", ownerMode: "default", neededMode: "accept-edits" };

it("words a step refusal with the app's names for agents and modes", () => {
	expect(approvalModeRefusalMessage("PIPELINE_STAGE_APPROVAL_MODE", details)).toBe(
		"The “test” step runs on Codex, which has no approval mode that asks as often as this task (Ask before every action on Claude Code). Choose another agent for the step, or set the task’s approval mode to Accept edits or wider.",
	);
	expect(approvalModeRefusalMessage("CREW_ROLE_APPROVAL_MODE", { ...details, kind: "role", name: "reviewer" })).toContain("The “reviewer” role runs on Codex");
});

it("shows the worded refusal wherever an API error is shown", () => {
	expect(apiErrorMessage({ code: "PIPELINE_STAGE_APPROVAL_MODE", message: "daemon text", details })).toContain("set the task’s approval mode to Accept edits");
	expect(apiErrorMessage({ code: "PIPELINE_STAGE_APPROVAL_MODE", message: "daemon text" })).toBe("daemon text");
	expect(apiErrorMessage({ code: "OTHER", message: "daemon text", details })).toBe("daemon text");
});

it("uses the selected locale", async () => {
	await appI18n.changeLanguage("fr");
	try {
		const text = approvalModeRefusalMessage("PIPELINE_STAGE_APPROVAL_MODE", details) ?? "";
		expect(text).toContain("L’étape « test » s’exécute avec Codex");
		expect(text).toContain("Accepter les modifications");
	} finally {
		await appI18n.changeLanguage("en");
	}
});
