import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const { postMock } = vi.hoisted(() => ({ postMock: vi.fn() }));

vi.mock("../lib/host-clients", async (importOriginal) => ({
	...(await importOriginal<typeof import("../lib/host-clients")>()),
	clientForSessionHost: () => ({ POST: postMock }),
}));
vi.mock("../hooks/useCloudCp", () => ({ useCloudCp: () => ({ client: {} }) }));

import { appI18n } from "../i18n";
import type { WorkspaceSession } from "../types/workspace";
import { sessionWorkerMessageMaxBytes } from "../hooks/useSendToSessionWorker";
import { RemoteWorkerPane } from "./RemoteWorkerPane";
import { TooltipProvider } from "./ui/tooltip";

const remote = (state: NonNullable<WorkspaceSession["workerHost"]>["state"]) => ({
	id: "vm-proj-1-1",
	workspaceId: "proj-1",
	workspaceName: "Project One",
	title: "remote task",
	provider: "claude-code" as const,
	kind: "worker" as const,
	mode: "chat" as const,
	status: "working" as const,
	updatedAt: "2026-12-10T00:00:00Z",
	prs: [],
	workerHost: { name: "ao-worker", state },
});

function renderPane(session = remote("connected")) {
	return render(
		<TooltipProvider>
			<RemoteWorkerPane session={session} topbarActions={<span data-testid="header-actions" />} />
		</TooltipProvider>,
	);
}

describe("RemoteWorkerPane", () => {
	beforeEach(async () => {
		await appI18n.changeLanguage("en");
		postMock.mockReset().mockResolvedValue({ error: undefined });
	});

	it("says where the worker runs and keeps the session's header actions", () => {
		renderPane();
		expect(screen.getByRole("heading", { name: "This worker runs on ao-worker" })).toBeInTheDocument();
		expect(screen.getByRole("img", { name: "Runs on ao-worker" })).toHaveAttribute("data-worker-host-state", "connected");
		expect(screen.getByTestId("header-actions")).toBeInTheDocument();
	});

	it("sends a message through the forwarded send route, even for a chat worker", async () => {
		const user = userEvent.setup();
		renderPane();
		const send = screen.getByRole("button", { name: "Send" });
		expect(send).toBeDisabled();

		await user.type(screen.getByLabelText("Message to the worker"), "rebase on main");
		await user.click(send);

		await waitFor(() =>
			expect(postMock).toHaveBeenCalledWith("/api/v1/sessions/{sessionId}/send", {
				params: { path: { sessionId: "vm-proj-1-1" } },
				body: { message: "rebase on main", userAuthored: true },
			}),
		);
		expect(postMock).not.toHaveBeenCalledWith("/api/v1/sessions/{sessionId}/conversation/messages", expect.anything());
		expect(await screen.findByRole("status")).toHaveTextContent("Sent");
		expect(screen.getByLabelText("Message to the worker")).toHaveValue("");
	});

	it("shows a refused send next to the field", async () => {
		const user = userEvent.setup();
		postMock.mockResolvedValue({ error: { message: "host is full" } });
		renderPane();

		await user.type(screen.getByLabelText("Message to the worker"), "hello");
		await user.click(screen.getByRole("button", { name: "Send" }));

		expect(await screen.findByRole("alert")).toHaveTextContent("host is full");
	});

	it("explains an unreachable server and holds the message", () => {
		renderPane(remote("unreachable"));
		expect(screen.getByText("ao-worker is unreachable. The status shown is the last one it reported.")).toBeInTheDocument();
		expect(screen.getByLabelText("Message to the worker")).toBeDisabled();
		expect(screen.getByRole("button", { name: "Send" })).toBeDisabled();
	});

	it("applies the send route's size limit to a remote chat worker", () => {
		expect(sessionWorkerMessageMaxBytes({ mode: "chat" })).toBeUndefined();
		expect(sessionWorkerMessageMaxBytes({ mode: "chat", workerHost: { name: "ao-worker", state: "connected" } })).toBeGreaterThan(0);
	});
});
