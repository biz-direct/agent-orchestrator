import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { WorkspaceSession } from "../types/workspace";
import { ParkedSessionNotice } from "./ParkedSessionNotice";

const postMock = vi.hoisted(() => vi.fn());
vi.mock("../lib/api-client", async (importOriginal) => ({
	...(await importOriginal<typeof import("../lib/api-client")>()),
	apiClient: { POST: postMock },
}));

const parkedWorker: WorkspaceSession = {
	id: "sess-1",
	workspaceId: "proj-1",
	workspaceName: "my-app",
	title: "Fix the thing",
	provider: "claude-code",
	kind: "worker",
	mode: "tui",
	status: "parked",
	displayStatus: "Parked",
	activity: { state: "exited", lastActivityAt: "2026-12-11T10:00:00Z" },
	parked: { parkedAt: "2026-12-11T10:00:00Z", reason: "manual", note: "waiting on PR #110" },
	updatedAt: "2026-12-11T10:00:00Z",
	prs: [],
};

function renderNotice(session: WorkspaceSession, placement: "terminal" | "composer" = "terminal") {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
	const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
	return render(<ParkedSessionNotice placement={placement} session={session} />, { wrapper });
}

describe("ParkedSessionNotice", () => {
	beforeEach(() => {
		postMock.mockReset().mockResolvedValue({ data: { ok: true }, error: undefined, response: { status: 200 } });
	});

	it("shows a parked terminal worker's reason with a Wake action, and wakes only when asked", async () => {
		renderNotice(parkedWorker);
		expect(screen.getByText("Parked")).toBeInTheDocument();
		expect(screen.getByText(/waiting on PR #110/)).toBeInTheDocument();
		expect(postMock).not.toHaveBeenCalled();

		fireEvent.click(screen.getByRole("button", { name: "Wake" }));
		await waitFor(() => expect(postMock).toHaveBeenCalledWith("/api/v1/sessions/{sessionId}/wake", {
			params: { path: { sessionId: "sess-1" } },
		}));
	});

	it("shows a failed wake as attention with its reason and a retry that wakes again", async () => {
		renderNotice({
			...parkedWorker,
			displayStatus: "Wake failed",
			parked: { ...parkedWorker.parked!, wakeFailedAt: "2026-12-11T10:05:00Z", wakeError: "claude: no conversation found" },
		});
		const alert = screen.getByRole("alert");
		expect(alert).toHaveTextContent("Wake failed");
		expect(alert).toHaveTextContent("claude: no conversation found");
		fireEvent.click(screen.getByRole("button", { name: "Retry wake" }));
		await waitFor(() => expect(postMock).toHaveBeenCalledWith("/api/v1/sessions/{sessionId}/wake", expect.anything()));
	});

	it("says why a wake request was refused", async () => {
		postMock.mockResolvedValue({ data: undefined, error: { code: "SESSION_OPERATION_IN_PROGRESS", message: "Another operation owns the session" }, response: { status: 409 } });
		renderNotice(parkedWorker, "composer");
		fireEvent.click(screen.getByRole("button", { name: "Wake" }));
		expect(await screen.findByText(/Another operation owns the session/)).toBeInTheDocument();
	});

	it("renders nothing for a worker that is not parked", () => {
		const { container } = renderNotice({ ...parkedWorker, parked: undefined, status: "exited" });
		expect(container).toBeEmptyDOMElement();
	});
});
