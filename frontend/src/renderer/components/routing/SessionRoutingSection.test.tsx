import { render, screen } from "@testing-library/react";
import { expect, it } from "vitest";
import type { WorkspaceSession } from "../../types/workspace";
import { SessionRoutingSection } from "./SessionRoutingSection";

const session = (routingDecision?: WorkspaceSession["routingDecision"]) => ({ id: "w1", workspaceId: "p", routingDecision }) as unknown as WorkspaceSession;

it("explains the model a routed worker launched with", () => {
	render(<SessionRoutingSection session={session({
		category: "visual-ui", categoryReason: "category_selected", reason: "subscription_headroom",
		candidate: { harness: "codex", model: "gpt-6.3-astra" }, effectiveEffort: "medium", detail: "Claude Code is at 92% of its weekly limit.",
	})} />);
	expect(screen.getByText("Smart routing")).toBeInTheDocument();
	expect(screen.getByText("Codex · gpt-6.3-astra · Medium")).toBeInTheDocument();
	expect(screen.getByText(/Category: visual-ui\. The preferred choice's subscription is near its limit/)).toBeInTheDocument();
	expect(screen.getByText("Claude Code is at 92% of its weekly limit.")).toBeInTheDocument();
});

it("renders nothing for a worker started without routing", () => {
	const { container } = render(<SessionRoutingSection session={session()} />);
	expect(container).toBeEmptyDOMElement();
});

it("shows quota and weight per account, including unknown usage", () => {
	render(<SessionRoutingSection session={session({
		category: "general", reason: "balanced_choice", detail: "",
		candidate: { harness: "codex", model: "sol", accountId: "team", accountName: "Team subscription" },
		candidates: [
			{ harness: "claude-code", model: "opus", accountId: "device-claude", liveWorkers: 2, weight: 0.167 },
			{ harness: "codex", model: "sol", accountId: "team", accountName: "Team subscription", window: "weekly window", remainingPercent: 80, liveWorkers: 1, weight: 0.4 },
		],
	})} />);
	const list = screen.getByRole("list", { name: "Candidate weights" });
	expect(list).toHaveTextContent("opus · device-claude · Usage unknown · 2 running · Weight 0.167");
	expect(list).toHaveTextContent("sol · Team subscription · 80% left in weekly window · 1 running · Weight 0.4");
});
