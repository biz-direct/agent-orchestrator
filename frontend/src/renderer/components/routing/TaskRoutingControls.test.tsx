import { render, screen } from "@testing-library/react";
import { expect, it } from "vitest";
import { TaskRoutingNote } from "./TaskRoutingControls";
import type { TaskRouting } from "./useTaskRouting";

const routing = (bypassesApprovals: boolean): TaskRouting => ({
	mode: "on", category: "", chooseCategory: () => undefined, categories: [], manual: false, bypassesApprovals,
	decision: { category: "general", categoryReason: "general_default", reason: "approved_choice", detail: "", candidate: { harness: "unreal-agent", model: "u1" } },
});

it("predicts the daemon's refusal of a routed Unreal agent without bypassed approvals", () => {
	render(<TaskRoutingNote routing={routing(false)} />);
	const note = screen.getByRole("alert");
	expect(note).toHaveTextContent("Smart routing can't start this task: A routed Unreal agent starts only with approvals bypassed.");
});

it("shows a routed Unreal agent as the pick when approvals are bypassed", () => {
	render(<TaskRoutingNote routing={routing(true)} />);
	expect(screen.getByRole("status")).toHaveTextContent(/^Smart routing picks /);
});

const onRouting = (category: string, decision: TaskRouting["decision"]): TaskRouting => ({
	mode: "on", category, chooseCategory: () => undefined, categories: [], manual: false, bypassesApprovals: false, decision,
});

it("says Fast is not switched to General when Fast has no choices", () => {
	render(<TaskRoutingNote routing={onRouting("fast", {
		category: "general", categoryReason: "unconfigured_fast", reason: "balanced_choice", detail: "",
		candidate: { harness: "claude-code", model: "opus", accountId: "a1" },
	})} />);
	const note = screen.getByRole("alert");
	expect(note).toHaveTextContent("Fast has no approved choices in this project, and Smart Routing never switches a category you chose. General has room: choose it instead.");
	expect(note).not.toHaveTextContent("so General applies");
});

it("names the first reset and the categories with room when every account is used up", () => {
	const reset = new Date(Date.now() + 60 * 60_000).toISOString();
	render(<TaskRoutingNote routing={onRouting("", {
		category: "general", categoryReason: "general_default", reason: "no_eligible_choice", detail: "",
		earliestResetAt: reset, roomInCategories: ["docs"],
		candidates: [{ harness: "codex", model: "sol", accountId: "c1", accountName: "Team B", remainingPercent: 0, window: "session (5h) window", resetsAt: reset, liveWorkers: 0, weight: 0 }],
	})} />);
	const note = screen.getByRole("alert");
	expect(note).toHaveTextContent(/All approved accounts are used up\. The first one has room again at .+\./);
	expect(note).toHaveTextContent("These categories have room: docs.");
	expect(screen.getByRole("list")).toHaveTextContent(/Team B · 0% left in session \(5h\) window · resets .+ · 0 running/);
});

it("explains a held-back pick, its reset and an estimated plan size", () => {
	const reset = new Date(Date.now() + 2 * 60 * 60_000).toISOString();
	render(<TaskRoutingNote routing={onRouting("", {
		category: "general", categoryReason: "general_default", reason: "balanced_choice", detail: "",
		candidate: { harness: "claude-code", model: "opus", accountId: "max" },
		candidates: [{ harness: "claude-code", model: "opus", accountId: "max", accountName: "Claude Max", remainingPercent: 8, window: "weekly window", resetsAt: reset, liveWorkers: 0, weight: 0.4, planSize: 5, reserve: true }],
	})} />);
	expect(screen.getByRole("status")).toHaveTextContent("Every account with more room is used up or unavailable, so this one is nearly empty.");
	expect(screen.getByRole("list")).toHaveTextContent(/Claude Max · 8% left in weekly window · resets .+ · plan counted as 5× \(estimate\) · held back: nearly empty/);
});
