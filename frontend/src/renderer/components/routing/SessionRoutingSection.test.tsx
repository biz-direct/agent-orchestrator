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
