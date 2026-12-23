import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { QueuedStartRows } from "./QueuedStartRows";
import { TooltipProvider } from "./ui/tooltip";

const mocks = vi.hoisted(() => ({ get: vi.fn(), post: vi.fn(), del: vi.fn() }));
vi.mock("../lib/api-client", async (importOriginal) => ({
	...await importOriginal<typeof import("../lib/api-client")>(),
	apiClient: { GET: mocks.get, POST: mocks.post, DELETE: mocks.del },
}));

const start = (over: Record<string, unknown>) => ({
	projectId: "proj-1", createdAt: "2026-12-22T10:00:00Z", expiresAt: "2026-12-30T10:00:00Z", ...over,
});

function Wrap({ children }: { children: ReactNode }) {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	return <QueryClientProvider client={client}><TooltipProvider>{children}</TooltipProvider></QueryClientProvider>;
}

describe("QueuedStartRows", () => {
	beforeEach(() => {
		mocks.get.mockResolvedValue({ data: { queuedStarts: [
			start({ id: "qs-at", displayName: "Fix login", state: "queued", resetsAt: "2026-12-22T16:05:00Z" }),
			start({ id: "qs-room", displayName: "Write docs", state: "queued" }),
			start({ id: "qs-failed", displayName: "Old task", state: "failed", reason: "its project was archived" }),
			start({ id: "qs-other", displayName: "Elsewhere", state: "queued", projectId: "proj-2" }),
			start({ id: "qs-slow", displayName: "Slow look", state: "queued", lookFailures: 3, reason: "Smart Routing could not be asked whether an account has room (catalog down); it keeps trying" }),
		] } });
		mocks.post.mockResolvedValue({ data: {} });
		mocks.del.mockResolvedValue({ data: undefined });
	});

	it("lists this project's queued starts with when each starts, and why one ended", async () => {
		render(<Wrap><QueuedStartRows projectId="proj-1" /></Wrap>);
		const list = await screen.findByRole("list", { name: "Queued tasks" });
		const rows = within(list).getAllByRole("listitem");
		expect(rows).toHaveLength(4);
		expect(rows[0]).toHaveTextContent(/^Fix login · Starts at .+Cancel$/);
		expect(rows[1]).toHaveTextContent("Write docs · Starts when an account has room");
		expect(rows[2]).toHaveTextContent("Old task · Not started: its project was archived");
		expect(rows[3]).toHaveTextContent("Slow look · Waiting longer: Smart Routing could not be asked whether an account has room (catalog down); it keeps trying");
		expect(screen.queryByText("Elsewhere")).not.toBeInTheDocument();
	});

	it("names the server a start waits for, and says it waits while this computer sleeps", async () => {
		mocks.get.mockResolvedValue({ data: { queuedStarts: [
			start({ id: "qs-named", displayName: "On one", state: "queued", server: "host-a", serverNamed: true }),
			start({ id: "qs-pool", displayName: "On any", state: "queued", server: "pool" }),
			start({ id: "qs-gone", displayName: "Gone", state: "failed", server: "host-a", reason: "server host-a was removed" }),
		] } });
		render(<Wrap><QueuedStartRows projectId="proj-1" /></Wrap>);
		const rows = within(await screen.findByRole("list", { name: "Queued tasks" })).getAllByRole("listitem");
		expect(rows[0]).toHaveTextContent("On one · On host-a · Starts when an account has room");
		expect(rows[1]).toHaveTextContent("On any · On a server · Starts when an account has room");
		expect(rows[2]).toHaveTextContent("Gone · Not started: server host-a was removed");
		fireEvent.focus(within(rows[0]).getByText("On one"));
		expect(await screen.findByRole("tooltip")).toHaveTextContent("If this computer is asleep then, it starts when it wakes.");
	});

	it("cancels a waiting start and dismisses an ended one", async () => {
		render(<Wrap><QueuedStartRows projectId="proj-1" /></Wrap>);
		const list = await screen.findByRole("list", { name: "Queued tasks" });
		fireEvent.click(within(within(list).getAllByRole("listitem")[0]).getByRole("button", { name: "Cancel" }));
		await waitFor(() => expect(mocks.post).toHaveBeenCalledWith("/api/v1/queued-starts/{queuedStartId}/cancel", { params: { path: { queuedStartId: "qs-at" } } }));
		fireEvent.click(within(list).getByRole("button", { name: "Dismiss" }));
		await waitFor(() => expect(mocks.del).toHaveBeenCalledWith("/api/v1/queued-starts/{queuedStartId}", { params: { path: { queuedStartId: "qs-failed" } } }));
	});

	it("renders nothing for a project with no queued starts", async () => {
		const { container } = render(<Wrap><QueuedStartRows projectId="proj-3" /></Wrap>);
		await waitFor(() => expect(mocks.get).toHaveBeenCalled());
		expect(container).toBeEmptyDOMElement();
	});
});
