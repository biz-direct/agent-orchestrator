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
