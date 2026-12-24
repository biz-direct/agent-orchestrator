import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { typeInLexicalEditor } from "../test/lexical";
import { useUiStore } from "../stores/ui-store";
import type { WorkspaceSession } from "../types/workspace";

const { localGet, localPost, terminal } = vi.hoisted(() => ({ localGet: vi.fn(), localPost: vi.fn(), terminal: { createMux: undefined as undefined | (() => unknown) } }));
vi.mock("../lib/api-client", async (importOriginal) => ({
	...await importOriginal<typeof import("../lib/api-client")>(),
	apiClient: { GET: localGet, POST: localPost },
	hasTrustedApiBaseUrl: () => true,
}));
vi.mock("../lib/telemetry", () => ({ captureRendererEvent: vi.fn() }));
vi.mock("@tanstack/react-router", async (importOriginal) => ({
	...await importOriginal<typeof import("@tanstack/react-router")>(),
	useNavigate: () => vi.fn(),
	useBlocker: () => undefined,
}));
vi.mock("../hooks/useCloudCp", () => ({ useCloudCp: () => ({ ready: false, baseUrl: "", client: {} }) }));
vi.mock("../hooks/useCloudOrg", () => ({ useCloudOrg: () => ({ org: undefined, ready: false }) }));
vi.mock("../lib/shell-context", async (importOriginal) => ({ ...await importOriginal<typeof import("../lib/shell-context")>(), useShell: () => ({ daemonStatus: { state: "ready" } }) }));
vi.mock("./SessionTopbarActions", () => ({ SessionTopbarActions: () => <div data-testid="shared-shell-topbar" /> }));
vi.mock("./SessionUsageSection", () => ({ SessionUsageSection: () => null }));
vi.mock("./NotificationCenter", () => ({ NotificationCenter: () => <button aria-label="Notifications" type="button" /> }));
vi.mock("./TerminalPane", () => ({
	TerminalPane: ({ createMux }: { createMux?: () => unknown }) => {
		terminal.createMux = createMux;
		return <div data-testid="worker-terminal" data-remote-mux={createMux ? "true" : "false"} />;
	},
}));

import { holdWorkerHost } from "../lib/host-clients";
import { muxUrlFromApiBase } from "../lib/terminal-mux";
import { remoteWorkspaceQueryKey } from "../hooks/useWorkspaceQuery";
import { workerHostLiveBase } from "../hooks/useWorkerHostRoute";
import { SessionView } from "./SessionView";
import { SessionTopbarProvider } from "./SessionTopbarPortal";
import { PageTopbarSurface } from "./PageTopbar";
import { TooltipProvider } from "./ui/tooltip";

const LIVE = workerHostLiveBase("http://127.0.0.1:4317", "vm");
const VM = { hostId: "h_vm", label: "vm", url: "http://192.168.1.20:3011", base: LIVE, workerHost: "vm" };
const SESSION_ID = "vm-app-1";

// The worker as this computer's session list knows it, from the server's mirror.
const workerSession = {
	id: SESSION_ID,
	workspaceId: "app",
	workspaceName: "App",
	title: "Fix the login form",
	status: "working",
	kind: "worker",
	mode: "chat",
	harness: "claude-code",
	prs: [],
	workerHost: { name: "vm", state: "unreachable" },
} as unknown as WorkspaceSession & { workerHost: NonNullable<WorkspaceSession["workerHost"]> };

function conversationBody(body: Record<string, unknown> = {}) {
	return { conversationId: "conversation-1", sessionId: SESSION_ID, harness: "claude-code", mode: "chat", controller: "ready", latestSequence: 1, activeBranchId: "branch-root", messages: [], activities: [], ...body };
}

function renderWorker(queryClient: QueryClient, mode: "chat" | "tui" = "chat") {
	return render(<QueryClientProvider client={queryClient}>
		<TooltipProvider><SessionTopbarProvider><PageTopbarSurface notifications>
			<SessionView hostId="h_vm" sessionId={SESSION_ID} workerSession={{ ...workerSession, mode }} />
		</PageTopbarSurface></SessionTopbarProvider></TooltipProvider>
	</QueryClientProvider>);
}

type Server = { offline: boolean; mode: "chat" | "tui"; requests: string[]; posts: string[] };

function stubServer(server: Server) {
	vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
		const request = input instanceof Request ? input : new Request(input);
		const url = request.url;
		const path = new URL(url).pathname;
		server.requests.push(url);
		if (!url.startsWith(LIVE)) throw new Error(`a remote worker's view read past its server's live route: ${url}`);
		if (server.offline) return Response.json({ code: "UPSTREAM_UNAVAILABLE", message: "The server vm did not answer" }, { status: 503 });
		if (path.endsWith("/api/v1/projects")) return Response.json({ projects: [{ id: "app", name: "App", path: "/home/ao/app" }] });
		if (path.endsWith("/api/v1/sessions")) return Response.json({ sessions: [{ id: SESSION_ID, projectId: "app", displayName: "Fix the login form", harness: "claude-code", status: "working", mode: server.mode, branch: "ao/vm-app-1", prs: [] }] });
		if (path.endsWith("/conversation")) return Response.json(conversationBody({ messages: [{ id: "m1", role: "assistant", text: "Working on the login form", sequence: 1 }] }));
		if (path.endsWith("/conversation/messages")) {
			server.posts.push(url);
			return Response.json({ state: "accepted", turnId: "turn-1" }, { status: 202 });
		}
		if (path.endsWith("/workspace/manifest")) {
			const files = [{ path: "src/login.tsx", status: "modified", additions: 3, deletions: 1, size: 10, binary: false }];
			return Response.json({ sessionId: SESSION_ID, workspaceVersion: "v1", files, sections: { committed: [], staged: [], unstaged: files, untracked: [] }, commits: [], summary: { additions: 3, deletions: 1, files: 1 }, truncated: false });
		}
		if (path.endsWith("/workspace/history")) return Response.json({ sessionId: SESSION_ID, commits: [] });
		return Response.json({});
	}));
}

let release: () => void = () => undefined;

beforeEach(() => {
	localGet.mockReset();
	localPost.mockReset();
	release = holdWorkerHost(VM);
});

afterEach(() => {
	release();
	useUiStore.setState({ inspectorSessions: {} });
	vi.unstubAllGlobals();
});

it("routes a server's terminal socket through the local daemon's live route", () => {
	expect(LIVE).toBe("http://127.0.0.1:4317/api/v1/worker-hosts/vm/live");
	expect(muxUrlFromApiBase(LIVE)).toBe("ws://127.0.0.1:4317/api/v1/worker-hosts/vm/live/mux");
});

it("shows a remote worker's live conversation from its server and sends there, with its changed files and no Browser", async () => {
	const server: Server = { offline: false, mode: "chat", requests: [], posts: [] };
	stubServer(server);
	const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	renderWorker(queryClient);

	expect(await screen.findByText("Working on the login form")).toBeInTheDocument();
	expect(screen.queryByTestId("remote-worker-pane")).not.toBeInTheDocument();
	await typeInLexicalEditor(screen.getByRole("combobox", { name: "Message the agent" }), "Also cover the empty password");
	await userEvent.click(screen.getByRole("button", { name: "Send message" }));
	await waitFor(() => expect(server.posts).toEqual([`${LIVE}/api/v1/sessions/${SESSION_ID}/conversation/messages`]));

	await userEvent.click(await screen.findByRole("button", { name: "Open inspector panel" }));
	await screen.findByRole("complementary", { name: "Session inspector" });
	expect(screen.queryByRole("tab", { name: "Browser" })).not.toBeInTheDocument();
	await userEvent.click(await screen.findByTestId("inspector-add-tab"));
	expect(screen.queryByTestId("inspector-launcher-item-browser")).not.toBeInTheDocument();
	await userEvent.click(await screen.findByTestId("inspector-launcher-item-files"));
	expect(await screen.findByRole("region", { name: "Session files" })).toBeInTheDocument();
	await waitFor(() => expect(server.requests).toContain(`${LIVE}/api/v1/sessions/${SESSION_ID}/workspace/manifest`));
	// Nothing about the worker went to this computer's own session routes.
	expect(localGet).not.toHaveBeenCalled();
	expect(localPost).not.toHaveBeenCalled();
});

it("attaches a terminal-mode worker's terminal on its server", async () => {
	stubServer({ offline: false, mode: "tui", requests: [], posts: [] });
	renderWorker(new QueryClient({ defaultOptions: { queries: { retry: false } } }), "tui");
	const opened: string[] = [];
	vi.stubGlobal("WebSocket", class {
		readyState = 0;
		constructor(url: string) { opened.push(url); }
		addEventListener() {}
		removeEventListener() {}
		send() {}
		close() {}
	});
	expect(await screen.findByTestId("worker-terminal")).toHaveAttribute("data-remote-mux", "true");
	const mux = terminal.createMux?.() as { dispose?: () => void } | undefined;
	expect(opened).toEqual(["ws://127.0.0.1:4317/api/v1/worker-hosts/vm/live/mux"]);
	mux?.dispose?.();
});

it("shows an unreachable server's last known state and recovers on its own when the server answers again", async () => {
	const server: Server = { offline: true, mode: "chat", requests: [], posts: [] };
	stubServer(server);
	const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	renderWorker(queryClient);

	const pane = await screen.findByTestId("remote-worker-pane");
	expect(pane).toHaveTextContent("This worker runs on vm");
	expect(pane).toHaveTextContent("vm is unreachable. The status shown is the last one it reported.");
	expect(screen.queryByTestId("session-missing")).not.toBeInTheDocument();

	// The server returns; the event stream's poll reads it again. No reload, no remount.
	server.offline = false;
	await act(async () => { await queryClient.invalidateQueries({ queryKey: remoteWorkspaceQueryKey("h_vm") }); });
	expect(await screen.findByText("Working on the login form")).toBeInTheDocument();
	expect(screen.queryByTestId("remote-worker-pane")).not.toBeInTheDocument();
});
