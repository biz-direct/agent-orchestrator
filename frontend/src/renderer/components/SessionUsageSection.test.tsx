import { render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { SessionUsageSummary } from "../hooks/useSessionUsageSummaries";
import type { WorkspaceSession } from "../types/workspace";
import { SessionUsageSection } from "./SessionUsageSection";

const h = vi.hoisted(() => ({
	rows: new Map<string, unknown>(),
	calls: [] as Array<[string | undefined, string | undefined]>,
}));
vi.mock("../hooks/useSessionUsageSummaries", () => ({
	useSessionUsageSummaries: (projectId?: string, hostId?: string) => {
		h.calls.push([projectId, hostId]);
		return { data: h.rows };
	},
}));

const session = { id: "sess-1", workspaceId: "proj-1" } as WorkspaceSession;
const cost = (totalNanos: number, coverage: "complete" | "partial" = "complete") =>
	({ totalNanos, coverage, inputNanos: null, outputNanos: null, cachedInputNanos: null }) as unknown as SessionUsageSummary["estimatedCost"];
const row = (over: Partial<SessionUsageSummary>): SessionUsageSummary => ({
	sessionId: "sess-1",
	estimatedCost: null,
	incomplete: false,
	processedTokens: null,
	totalTokens: 0,
	...over,
});

describe("SessionUsageSection", () => {
	beforeEach(() => {
		h.rows = new Map();
		h.calls = [];
	});

	it("shows the session's estimated cost and tokens", () => {
		h.rows.set("sess-1", row({ estimatedCost: cost(1_230_000_000), processedTokens: 45_600 }));
		render(<SessionUsageSection session={session} />);
		expect(screen.getByText("Usage & cost")).toBeInTheDocument();
		expect(screen.getByTestId("session-usage-cost")).toHaveTextContent("$1.23");
		expect(screen.getByTestId("session-usage-tokens")).toHaveTextContent("45.6K");
		expect(screen.getByTestId("session-usage-tokens")).toHaveAttribute("title", "45600 tokens");
		expect(screen.queryByRole("note")).toBeNull();
		expect(h.calls[0]).toEqual(["proj-1", undefined]);
	});

	it("reads from the session's host", () => {
		h.rows.set("sess-1", row({ processedTokens: 10 }));
		render(<SessionUsageSection hostId="h_remote" session={session} />);
		expect(h.calls[0]).toEqual(["proj-1", "h_remote"]);
	});

	it("says so when tokens are known but the cost is not", () => {
		h.rows.set("sess-1", row({ processedTokens: 900 }));
		render(<SessionUsageSection session={session} />);
		expect(screen.getByTestId("session-usage-cost")).toHaveTextContent("Cost telemetry unavailable");
		expect(screen.getByTestId("session-usage-tokens")).toHaveTextContent("900");
	});

	it("warns when the figures are incomplete or only partly priced", () => {
		h.rows.set("sess-1", row({ estimatedCost: cost(5_000_000_000, "partial"), processedTokens: 1_000 }));
		const { unmount } = render(<SessionUsageSection session={session} />);
		expect(screen.getByRole("note")).toHaveTextContent("these figures may be low");
		unmount();
		h.rows.set("sess-1", row({ estimatedCost: cost(5_000_000_000), processedTokens: 1_000, incomplete: true }));
		render(<SessionUsageSection session={session} />);
		expect(screen.getByRole("note")).toBeInTheDocument();
	});

	it("renders nothing before the session has usage", () => {
		const { container, rerender } = render(<SessionUsageSection session={session} />);
		expect(container).toBeEmptyDOMElement();
		h.rows.set("sess-1", row({ processedTokens: 0 }));
		rerender(<SessionUsageSection session={session} />);
		expect(container).toBeEmptyDOMElement();
	});

	it("renders nothing for a Cloud session and does not read local usage for it", () => {
		h.rows.set("sess-1", row({ estimatedCost: cost(1_000_000_000), processedTokens: 5 }));
		const { container } = render(<SessionUsageSection session={{ ...session, cloud: {} } as WorkspaceSession} />);
		expect(container).toBeEmptyDOMElement();
		expect(h.calls[0]).toEqual([undefined, undefined]);
	});
});
