import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, renderHook, waitFor } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import type { WorkspaceSession } from "../types/workspace";
import { SessionAccountSummary, useSessionAccountSwitch } from "./SessionAccountSummary";

const { getMock, putMock, hostsAsked } = vi.hoisted(() => ({ getMock: vi.fn(), putMock: vi.fn(), hostsAsked: [] as Array<string | undefined> }));

vi.mock("../lib/preview-mode", () => ({ usesPreviewWorkspaceData: false }));

vi.mock("../lib/api-client", () => ({
	apiClient: { GET: getMock, POST: vi.fn(), PUT: putMock },
	getApiBaseUrl: () => "http://127.0.0.1:3001",
	// Trusted, so a local session's move status is read; the cloud one must not be.
	hasTrustedApiBaseUrl: () => true,
	subscribeApiBaseUrl: () => () => {},
	apiErrorMessage: (error: unknown) => error instanceof Error ? error.message : "Request failed",
}));

vi.mock("../lib/host-clients", async (importOriginal) => ({
	...await importOriginal<typeof import("../lib/host-clients")>(),
	clientForSessionHost: (hostId?: string) => {
		hostsAsked.push(hostId);
		return { GET: getMock, PUT: putMock };
	},
}));

vi.mock("../hooks/useCloudCp", async (importOriginal) => ({
	...await importOriginal<typeof import("../hooks/useCloudCp")>(),
	useCloudCp: () => ({ client: {}, ready: false, baseUrl: "" }),
}));

const session = (id: string, overrides: Partial<WorkspaceSession> = {}) =>
	({ id, provider: "claude-code", isTerminated: false, ...overrides }) as WorkspaceSession;

const sessionIdOf = (options: unknown) => (options as { params?: { path?: { sessionId?: string } } } | undefined)?.params?.path?.sessionId;

// A cloud session has no row in the local daemon: its summary is hidden and
// asks the local daemon for neither its account nor a move.
it("asks the local daemon about a local session's account, never a cloud session's", async () => {
	getMock.mockImplementation((path: string) => Promise.resolve({ data: path === "/api/v1/agents/accounts" ? { accounts: [] } : {} }));
	const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	const { unmount } = render(<QueryClientProvider client={queryClient}>
		<SessionAccountSummary session={session("s-cloud", { cloud: { orgId: "org-1" } })} />
		<SessionAccountSummary session={session("s-local")} />
	</QueryClientProvider>);

	await waitFor(() => {
		const paths = getMock.mock.calls.filter(([, options]) => sessionIdOf(options) === "s-local").map(([path]) => path);
		expect(paths).toEqual(expect.arrayContaining(["/api/v1/agents/accounts/sessions/{sessionId}", "/api/v1/sessions/{sessionId}/interface-transition"]));
	});
	expect(getMock.mock.calls.filter(([, options]) => sessionIdOf(options) === "s-cloud")).toEqual([]);
	// Let every query settle and React Query deliver its batched updates (on a
	// timer) while the DOM still exists: one landing after the environment is
	// torn down throws "window is not defined".
	await waitFor(() => expect(queryClient.isFetching()).toBe(0));
	unmount();
	queryClient.clear();
	await new Promise((resolve) => setTimeout(resolve, 0));
});

it("asks a remote session's own host about its account", async () => {
	hostsAsked.length = 0;
	getMock.mockImplementation((path: string) => Promise.resolve({ data: path === "/api/v1/agents/accounts" ? { accounts: [] } : {} }));
	const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	render(<QueryClientProvider client={queryClient}>
		<SessionAccountSummary session={session("s-remote", { hostId: "box-a" })} />
	</QueryClientProvider>);

	await waitFor(() => expect(hostsAsked.filter((host) => host === "box-a").length).toBeGreaterThanOrEqual(3));
	expect(hostsAsked.every((host) => host === "box-a")).toBe(true);
});

it("lists a session on the CLI login once, not beside the saved account holding the same login", async () => {
	getMock.mockImplementation((path: string) => Promise.resolve({ data:
		path === "/api/v1/agents/accounts" ? { accounts: [
			{ id: "device-claude", provider: "claude", device: true, email: "a@example.com", orgId: "org-a", signedIn: true, sameLoginAs: "acct-a" },
			{ id: "acct-a", provider: "claude", email: "a@example.com", orgId: "org-a", signedIn: true, default: true },
			{ id: "acct-b", provider: "claude", email: "b@example.com", orgId: "org-b", signedIn: true },
		] }
		: path === "/api/v1/agents/accounts/sessions/{sessionId}" ? { claude: "device-claude" }
		: {} }));
	const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	const { result, unmount } = renderHook(() => useSessionAccountSwitch(session("s-cli")), {
		wrapper: ({ children }) => <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>,
	});

	await waitFor(() => expect(result.current.choice?.value).toBe("device-claude"));
	expect(result.current.choice?.options.map(({ id, label }) => [id, label])).toEqual([["device-claude", "a@example.com"], ["acct-b", "b@example.com"]]);

	await waitFor(() => expect(queryClient.isFetching()).toBe(0));
	unmount();
	queryClient.clear();
	await new Promise((resolve) => setTimeout(resolve, 0));
});

it("keeps a rejected move's reason so the composer can show it", async () => {
	getMock.mockImplementation((path: string) => Promise.resolve({ data:
		path === "/api/v1/agents/accounts" ? { accounts: [
			{ id: "acct-a", provider: "claude", email: "a@example.com", signedIn: true },
			{ id: "acct-b", provider: "claude", email: "b@example.com", signedIn: true },
		] }
		: path === "/api/v1/agents/accounts/sessions/{sessionId}" ? { claude: "acct-a" }
		: {} }));
	putMock.mockResolvedValue({ error: new Error("The account is signed out; sign it in again first") });
	const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	const { result, unmount } = renderHook(() => useSessionAccountSwitch(session("s-move")), {
		wrapper: ({ children }) => <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>,
	});

	await waitFor(() => expect(result.current.choice?.value).toBe("acct-a"));
	act(() => result.current.choice?.onPick("acct-b"));
	await waitFor(() => expect(result.current.error).toBe("The account is signed out; sign it in again first"));
	expect(putMock).toHaveBeenCalledWith("/api/v1/agents/accounts/sessions/{sessionId}", expect.objectContaining({ body: { accountId: "acct-b" } }));
	act(() => result.current.clearError());
	expect(result.current.error).toBe("");

	await waitFor(() => expect(queryClient.isFetching()).toBe(0));
	unmount();
	queryClient.clear();
	await new Promise((resolve) => setTimeout(resolve, 0));
});

it("shows the chosen account's badge in the session account picker", async () => {
	getMock.mockImplementation((path: string) => Promise.resolve({ data:
		path === "/api/v1/agents/accounts" ? { accounts: [
			{ id: "acct-a", provider: "claude", name: "Cristian Account", email: "a@example.com", color: "blue", signedIn: true, default: true },
			{ id: "acct-b", provider: "claude", name: "Company Account", email: "b@example.com", signedIn: true },
		] }
		: path === "/api/v1/agents/accounts/sessions/{sessionId}" ? { claude: "acct-a" }
		: {} }));
	const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	const { findByRole, unmount } = render(<QueryClientProvider client={queryClient}>
		<SessionAccountSummary session={session("s-badge")} />
	</QueryClientProvider>);

	const badge = await findByRole("img", { name: "Cristian Account" });
	expect(badge).toHaveTextContent("CA");
	expect(badge.querySelector(".bg-\\(--account-color-blue\\)")).not.toBeNull();

	await waitFor(() => expect(queryClient.isFetching()).toBe(0));
	unmount();
	queryClient.clear();
	await new Promise((resolve) => setTimeout(resolve, 0));
});

it("finds an account by its name when typing on the picker, past the badge letters", async () => {
	putMock.mockReset();
	putMock.mockResolvedValue({ data: {} });
	getMock.mockImplementation((path: string) => Promise.resolve({ data:
		path === "/api/v1/agents/accounts" ? { accounts: [
			{ id: "acct-a", provider: "claude", name: "Cristian Account", email: "a@example.com", color: "blue", signedIn: true, default: true },
			{ id: "acct-b", provider: "claude", name: "Company Account", email: "b@example.com", signedIn: true },
			{ id: "acct-c", provider: "claude", name: "Cab Team", email: "c@example.com", signedIn: true },
		] }
		: path === "/api/v1/agents/accounts/sessions/{sessionId}" ? { claude: "acct-a" }
		: {} }));
	const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	const { findByRole, unmount } = render(<QueryClientProvider client={queryClient}>
		<SessionAccountSummary session={session("s-type")} />
	</QueryClientProvider>);

	const trigger = await findByRole("combobox");
	await findByRole("img", { name: "Cristian Account" });
	trigger.focus();
	// Matched on "CA" + name, "ca" would hit the current "CA·Cristian" row and
	// "cab" nothing, so the move would stop at "Company Account".
	for (const key of "cab") fireEvent.keyDown(trigger, { key });

	await waitFor(() => expect(putMock).toHaveBeenLastCalledWith("/api/v1/agents/accounts/sessions/{sessionId}", expect.objectContaining({ body: expect.objectContaining({ accountId: "acct-c" }) })));

	await waitFor(() => expect(queryClient.isFetching()).toBe(0));
	unmount();
	queryClient.clear();
	await new Promise((resolve) => setTimeout(resolve, 0));
});

it("follows the binding once it is read again after a move, whatever the host's clock says", async () => {
	// The move's time is the daemon's clock; a remote host's can run ahead of this machine's.
	const ahead = new Date(Date.now() + 365 * 24 * 60 * 60 * 1000).toISOString();
	getMock.mockImplementation((path: string) => Promise.resolve({ data:
		path === "/api/v1/agents/accounts" ? { accounts: [
			{ id: "acct-a", provider: "claude", email: "a@example.com", signedIn: true },
			{ id: "acct-b", provider: "claude", email: "b@example.com", signedIn: true },
		] }
		// The session was moved to acct-b, then back to acct-a some other way.
		: path === "/api/v1/agents/accounts/sessions/{sessionId}" ? { claude: "acct-a" }
		: path === "/api/v1/sessions/{sessionId}/interface-transition" ? { supported: true, targetMode: "chat", transition: {
			id: "move-1", sessionId: "s-clock", phase: "completed", sourceAccountId: "acct-a", targetAccountId: "acct-b", updatedAt: ahead,
		} }
		: {} }));
	const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	const { result, unmount } = renderHook(() => useSessionAccountSwitch(session("s-clock")), {
		wrapper: ({ children }) => <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>,
	});

	await waitFor(() => expect(getMock.mock.calls.filter(([path, options]) =>
		path === "/api/v1/agents/accounts/sessions/{sessionId}" && sessionIdOf(options) === "s-clock").length).toBeGreaterThanOrEqual(2));
	await waitFor(() => expect(result.current.choice?.value).toBe("acct-a"));

	await waitFor(() => expect(queryClient.isFetching()).toBe(0));
	unmount();
	queryClient.clear();
	await new Promise((resolve) => setTimeout(resolve, 0));
});

// A remote worker routed to its server lists and moves between that server's
// accounts, through the server's route, and says how to add another there. Not
// routed to its server, it shows none: this computer's accounts are not the server's.
it("lists and switches a remote worker between its server's accounts", async () => {
	const { holdWorkerHost } = await import("../lib/host-clients");
	const { useUiStore } = await import("../stores/ui-store");
	const release = holdWorkerHost({ hostId: "h_vm", label: "vm", url: "http://vm.test", base: "http://127.0.0.1:3001/api/v1/worker-hosts/vm/live", workerHost: "vm" });
	hostsAsked.length = 0;
	putMock.mockReset();
	putMock.mockResolvedValue({ data: { transition: { id: "move-1", phase: "requested", targetAccountId: "server-work" } } });
	getMock.mockImplementation((path: string) => Promise.resolve({ data:
		path === "/api/v1/agents/accounts" ? { accounts: [
			{ id: "server-main", provider: "codex", email: "main@example.com", signedIn: true, default: true },
			{ id: "server-work", provider: "codex", email: "work@example.com", signedIn: true },
		] }
		: path === "/api/v1/agents/accounts/sessions/{sessionId}" ? { codex: "server-main" }
		: {} }));
	const remote = session("vm-app-1", { provider: "codex", workerHost: { name: "vm", state: "connected" } as WorkspaceSession["workerHost"] });
	const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>;

	const unrouted = renderHook(() => useSessionAccountSwitch(remote, "local"), { wrapper });
	expect(unrouted.result.current.shown).toBe(false);
	unrouted.unmount();

	const { result, unmount } = renderHook(() => useSessionAccountSwitch(remote, "h_vm"), { wrapper });
	await waitFor(() => expect(result.current.choice?.value).toBe("server-main"));
	expect(result.current.server).toBe("vm");
	expect(result.current.choice?.options.map((option) => option.id)).toEqual(["server-main", "server-work"]);
	act(() => result.current.choice?.onPick("server-work"));
	await waitFor(() => expect(putMock).toHaveBeenCalledWith("/api/v1/agents/accounts/sessions/{sessionId}", expect.objectContaining({
		params: { path: { sessionId: "vm-app-1" } }, body: { accountId: "server-work" },
	})));
	expect(hostsAsked.every((host) => host === "h_vm")).toBe(true);
	unmount();

	const view = render(<SessionAccountSummary session={remote} hostId="h_vm" />, { wrapper });
	expect(await view.findByText("Accounts on server vm. To use another, add it to the server first.")).toBeInTheDocument();
	fireEvent.click(view.getByRole("button", { name: "Add to server…" }));
	expect(useUiStore.getState().settingsModal).toMatchObject({ scope: "global", section: "harness", focusAgentId: "codex" });
	view.unmount();

	// Adding to a server is Codex-only: a Claude Code worker there gets no such hint.
	getMock.mockImplementation((path: string) => Promise.resolve({ data:
		path === "/api/v1/agents/accounts" ? { accounts: [
			{ id: "claude-a", provider: "claude", email: "a@example.com", signedIn: true, default: true },
			{ id: "claude-b", provider: "claude", email: "b@example.com", signedIn: true },
		] }
		: path === "/api/v1/agents/accounts/sessions/{sessionId}" ? { claude: "claude-a" }
		: {} }));
	const claude = render(<SessionAccountSummary session={{ ...remote, id: "vm-app-2", provider: "claude-code" }} hostId="h_vm" />, { wrapper });
	expect(await claude.findByTestId("session-account-summary")).toBeInTheDocument();
	expect(claude.queryByRole("button", { name: "Add to server…" })).toBeNull();

	await waitFor(() => expect(queryClient.isFetching()).toBe(0));
	claude.unmount();
	release();
	queryClient.clear();
	await new Promise((resolve) => setTimeout(resolve, 0));
});
