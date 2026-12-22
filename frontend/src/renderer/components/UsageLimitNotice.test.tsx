import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { SessionUsageLimit, WorkspaceSession } from "../types/workspace";
import { UsageLimitNotice } from "./UsageLimitNotice";

const now = new Date("2026-12-21T12:00:00Z");

function worker(usageLimit?: SessionUsageLimit): WorkspaceSession {
	return {
		id: "sess-1",
		workspaceId: "proj-1",
		workspaceName: "my-app",
		title: "Fix the thing",
		provider: "codex",
		kind: "worker",
		mode: "tui",
		status: "idle",
		displayStatus: "Idle",
		activity: { state: "idle", lastActivityAt: "2026-12-21T11:00:00Z" },
		updatedAt: "2026-12-21T11:00:00Z",
		prs: [],
		...(usageLimit ? { usageLimit } : {}),
	};
}

const at = (iso: string) => new Intl.DateTimeFormat("en", { hour: "numeric", minute: "2-digit" }).format(new Date(iso));

describe("UsageLimitNotice", () => {
	it("shows nothing without a usage limit", () => {
		const { container } = render(<UsageLimitNotice now={now} session={worker()} />);
		expect(container).toBeEmptyDOMElement();
	});

	it("says when AO continues a waiting session", () => {
		render(<UsageLimitNotice now={now} session={worker({ phase: "waiting", automatic: true, resetsAt: "2026-12-21T16:04:00Z", resumeAt: "2026-12-21T16:05:00Z" })} />);
		expect(screen.getByRole("status")).toHaveTextContent(`Usage limit reached · continues automatically at ${at("2026-12-21T16:05:00Z")}`);
		expect(screen.getByText(/check what its last turn already did/)).toBeInTheDocument();
	});

	it("says it is moving to another account", () => {
		render(<UsageLimitNotice now={now} session={worker({ phase: "moving", automatic: true })} />);
		expect(screen.getByRole("status")).toHaveTextContent("moving to another account with room");
	});

	it("shows the reset when handoff is off", () => {
		render(<UsageLimitNotice now={now} session={worker({ phase: "waiting", automatic: false, resetsAt: "2026-12-21T16:04:00Z" })} />);
		expect(screen.getByRole("status")).toHaveTextContent(`resets at ${at("2026-12-21T16:04:00Z")}`);
		expect(screen.getByText(/Automatic account handoff is off/)).toBeInTheDocument();
	});

	it("explains why AO stopped", () => {
		render(<UsageLimitNotice now={now} session={worker({ phase: "stopped", automatic: false, stopReason: "the worker had reported done", resetsAt: "2026-12-22T09:00:00Z" })} />);
		expect(screen.getByRole("alert")).toHaveTextContent("not continued automatically");
		expect(screen.getByText("the worker had reported done")).toBeInTheDocument();
		expect(screen.getByText(/resets at/)).toBeInTheDocument();
	});
});
