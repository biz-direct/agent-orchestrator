import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { beforeEach, expect, it, vi } from "vitest";
import type { WorkspaceSession } from "../types/workspace";
import { BuiltinPromptOutOfDateSessions, BuiltinPromptSessionNotice } from "./BuiltinPromptNotice";

const { postMock, navigateMock, sessionsMock, roleSessionsMock } = vi.hoisted(() => ({
	postMock: vi.fn(),
	navigateMock: vi.fn(),
	sessionsMock: vi.fn(),
	roleSessionsMock: vi.fn(),
}));

vi.mock("../lib/host-clients", async (importOriginal) => ({
	...(await importOriginal<typeof import("../lib/host-clients")>()),
	clientForSessionHost: () => ({ POST: postMock }),
}));
vi.mock("@tanstack/react-router", () => ({ useNavigate: () => navigateMock, useRouter: () => ({ navigate: navigateMock }) }));
vi.mock("../hooks/usePromptViews", () => ({ usePromptSessions: sessionsMock, useRolePromptSessions: roleSessionsMock }));

function wrap(children: ReactNode) {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
	return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}

const worker = { id: "app-3", kind: "worker", workspaceId: "app" } as WorkspaceSession;
const orchestrator = { id: "app-orchestrator", kind: "orchestrator", workspaceId: "app" } as WorkspaceSession;

beforeEach(() => {
	postMock.mockReset();
	navigateMock.mockReset();
	sessionsMock.mockReset().mockReturnValue({
		data: [
			{ sessionId: "app-3", role: "worker", freshness: "current", builtinOutOfDate: true },
			{ sessionId: "app-orchestrator", role: "orchestrator", freshness: "current", builtinOutOfDate: true },
			{ sessionId: "app-4", role: "worker", freshness: "current" },
		],
	});
	roleSessionsMock.mockReset();
});

it("shows nothing for a session that is current or unknown", () => {
	render(wrap(<BuiltinPromptSessionNotice session={{ ...worker, id: "app-4" } as WorkspaceSession} />));
	expect(screen.queryByTestId("builtin-prompt-session-notice")).not.toBeInTheDocument();
	render(wrap(<BuiltinPromptSessionNotice session={{ ...worker, id: "app-9" } as WorkspaceSession} />));
	expect(screen.queryByTestId("builtin-prompt-session-notice")).not.toBeInTheDocument();
});

it("lets a worker start fresh with a text handoff and opens the new session", async () => {
	postMock.mockResolvedValue({ data: { sessionId: "app-5", displayName: "Fork" } });
	render(wrap(<BuiltinPromptSessionNotice session={worker} />));
	expect(screen.getByText("Built-in instructions out of date")).toBeInTheDocument();
	await userEvent.click(screen.getByRole("button", { name: "Start fresh with handoff" }));
	await waitFor(() => expect(navigateMock).toHaveBeenCalled());
	expect(postMock.mock.calls[0][0]).toBe("/api/v1/sessions/{sessionId}/fork");
	expect(postMock.mock.calls[0][1]).toMatchObject({ params: { path: { sessionId: "app-3" } }, body: { textHandoff: true } });
	expect(navigateMock).toHaveBeenLastCalledWith({ to: "/projects/$projectId/sessions/$sessionId", params: { projectId: "app", sessionId: "app-5" } });
});

it("shows the daemon's refusal when a handoff isn't available", async () => {
	postMock.mockResolvedValue({
		error: { error: { code: "FORK_TEXT_HANDOFF_UNAVAILABLE", message: "Starting fresh with a handoff isn't available for this agent." } },
	});
	render(wrap(<BuiltinPromptSessionNotice session={worker} />));
	await userEvent.click(screen.getByRole("button", { name: "Start fresh with handoff" }));
	expect(await screen.findByTestId("builtin-prompt-start-fresh-error")).toBeInTheDocument();
	expect(navigateMock).not.toHaveBeenCalled();
});

it("sends the same request id again after a lost or server-error answer", async () => {
	postMock
		.mockRejectedValueOnce(new TypeError("Failed to fetch"))
		.mockResolvedValueOnce({ error: { error: { code: "SESSION_FORK_FAILED", message: "boom" } }, response: { status: 500 } })
		.mockResolvedValueOnce({ data: { sessionId: "app-5", displayName: "Fork" }, response: { status: 201 } });
	render(wrap(<BuiltinPromptSessionNotice session={worker} />));
	const button = screen.getByRole("button", { name: "Start fresh with handoff" });
	await userEvent.click(button);
	await screen.findByTestId("builtin-prompt-start-fresh-error");
	await userEvent.click(button);
	await waitFor(() => expect(postMock).toHaveBeenCalledTimes(2));
	await screen.findByText("boom");
	await userEvent.click(button);
	await waitFor(() => expect(navigateMock).toHaveBeenCalled());
	const ids = postMock.mock.calls.map((call) => call[1].body.clientRequestId);
	expect(new Set(ids).size).toBe(1);
});

it("starts over with a new request id after a definite refusal", async () => {
	postMock
		.mockResolvedValueOnce({
			error: { error: { code: "CLIENT_REQUEST_INCOMPLETE", message: "This task is still starting or its prior launch did not finish" } },
			response: { status: 409 },
		})
		.mockResolvedValueOnce({ data: { sessionId: "app-5", displayName: "Fork" }, response: { status: 201 } });
	render(wrap(<BuiltinPromptSessionNotice session={worker} />));
	const button = screen.getByRole("button", { name: "Start fresh with handoff" });
	await userEvent.click(button);
	await screen.findByTestId("builtin-prompt-start-fresh-error");
	await userEvent.click(button);
	await waitFor(() => expect(navigateMock).toHaveBeenCalled());
	const [first, second] = postMock.mock.calls.map((call) => call[1].body.clientRequestId);
	expect(first).not.toBe(second);
});

it("gives an orchestrator the line and one sentence, with no action", () => {
	render(wrap(<BuiltinPromptSessionNotice session={orchestrator} />));
	expect(screen.getByTestId("builtin-prompt-session-notice")).toHaveTextContent(
		"Built-in instructions out of date A replacement starts without this conversation's memory.",
	);
	expect(screen.queryByRole("button")).not.toBeInTheDocument();
});

it("lists out-of-date sessions in Settings, and nothing when none are", () => {
	roleSessionsMock.mockReturnValue([
		{ data: [{ sessionId: "app-orchestrator", projectId: "app", role: "orchestrator", freshness: "unknown", builtinOutOfDate: true }] },
		{ data: [{ sessionId: "app-4", projectId: "app", role: "worker", freshness: "current" }] },
	]);
	const { unmount } = render(<BuiltinPromptOutOfDateSessions />);
	expect(screen.getByRole("button", { name: "Open session app-orchestrator" })).toBeInTheDocument();
	expect(screen.queryByRole("button", { name: "Open session app-4" })).not.toBeInTheDocument();
	expect(screen.queryByText("could not compare")).not.toBeInTheDocument();
	unmount();
	roleSessionsMock.mockReturnValue([{ data: [] }, { data: [{ sessionId: "app-4", role: "worker", freshness: "current" }] }]);
	render(<BuiltinPromptOutOfDateSessions />);
	expect(screen.queryByTestId("builtin-prompt-out-of-date")).not.toBeInTheDocument();
});
