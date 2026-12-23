import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { apiClient, setApiBaseUrl } from "../../lib/api-client";
import { aoBridge } from "../../lib/bridge";
import { TooltipProvider } from "../ui/tooltip";
import { ServersSection, serverSetupCommand, serversQueryKey, type WorkerHost } from "./ServersSection";

function renderSection() {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	render(
		<QueryClientProvider client={client}>
			<TooltipProvider>
				<ServersSection />
			</TooltipProvider>
		</QueryClientProvider>,
	);
	return client;
}

function host(overrides: Partial<WorkerHost> = {}): WorkerHost {
	return {
		name: "build-box",
		url: "http://192.168.68.90:3011",
		hostId: "host-1",
		addedAt: "2026-12-10T10:00:00Z",
		state: "connected",
		liveWorkers: 1,
		workerLimit: 3,
		retentionDays: 30,
		idleNoticeMinutes: 120,
		protocolVersion: 1,
		updateAvailable: false,
		autoUpdate: "default",
		...overrides,
	};
}

function listing(hosts: WorkerHost[]) {
	return vi.spyOn(apiClient, "GET").mockResolvedValue({ data: { hosts } } as never);
}

function apiError(code: string, message: string, details?: Record<string, unknown>) {
	return { error: { code, message, error: message, ...(details ? { details } : {}) } } as never;
}

async function openAddForm() {
	fireEvent.click(await screen.findByRole("button", { name: "Add server" }));
	const dialog = await screen.findByRole("dialog");
	const form = within(dialog);
	fireEvent.change(form.getByLabelText("Name"), { target: { value: "build-box" } });
	fireEvent.change(form.getByLabelText("Address"), { target: { value: "192.168.68.90:3011" } });
	fireEvent.change(form.getByLabelText("Connection password"), { target: { value: "secret" } });
	return form;
}

describe("ServersSection", () => {
	afterEach(() => vi.restoreAllMocks());

	it("shows an empty list when no server is added", async () => {
		const get = listing([]);
		renderSection();
		expect(await screen.findByText("No servers. Workers run on this computer.")).toBeInTheDocument();
		expect(screen.queryAllByTestId("server-row")).toHaveLength(0);
		// Only the local daemon is asked: no AO Cloud call.
		expect(get.mock.calls.map((call) => (call as unknown[])[0])).toEqual(["/api/v1/worker-hosts"]);
	});


	it("manages server Codex accounts and stops showing them when the server goes offline", async () => {
		const saved = { id: "server-work", name: "Work", email: "work@example.test", signedIn: true, default: false, device: false };
		const main = { id: "device-codex", name: "Main", email: "main@example.test", signedIn: true, default: true, device: true };
		const limits = (usedPercent: number) => ({ windows: [{ id: "codex:Weekly", label: "Weekly", usedPercent }] });
		let rows = [{ ...main, limits: limits(100) }, { ...saved, limits: {
			windows: [...limits(25).windows, { id: "codex_spark:Weekly", label: "Spark · Weekly", usedPercent: 100 }],
		} }];
		const apiKey = { id: "api-work", name: "Work API key", email: "", signedIn: false, loggedIn: true, kind: "api_key", default: false, device: false, limits: limits(100) };
		let server = host();
		const get = vi.spyOn(apiClient, "GET").mockImplementation(((path: string) => Promise.resolve({
			data: path === "/api/v1/worker-hosts" ? { hosts: [server] }
				: path === "/api/v1/worker-hosts/{name}/accounts" ? { accounts: rows } : { accounts: [] },
		})) as never);
		const post = vi.spyOn(apiClient, "POST").mockImplementation(((path: string) => {
			if (path.endsWith("/default")) {
				rows = rows.map((row) => ({ ...row, default: row.id === saved.id }));
				return Promise.resolve({ response: new Response(null, { status: 204 }) });
			}
			return Promise.resolve({ data: { host: server } });
		}) as never);
		const remove = vi.spyOn(apiClient, "DELETE").mockImplementation((() => {
			rows = [{ ...main, limits: limits(100) }];
			return Promise.resolve({ response: new Response(null, { status: 204 }) });
		}) as never);
		renderSection();
		const list = within(await screen.findByRole("region", { name: "Codex accounts" }));
		expect(await list.findByText(/work@example\.test · Signed in/)).toBeInTheDocument();
		expect(list.getByText(/Weekly: 75% left/)).toBeInTheDocument();
		expect(list.queryByRole("button", { name: "Add to server…" })).not.toBeInTheDocument();
		expect(list.queryByRole("button", { name: "Remove Main" })).not.toBeInTheDocument();

		fireEvent.click(list.getByRole("button", { name: "Make Work default" }));
		expect(await list.findByText(/work@example\.test · Signed in · Default for new tasks/)).toBeInTheDocument();
		expect(post).toHaveBeenCalledWith("/api/v1/worker-hosts/{name}/accounts/{accountId}/default", {
			params: { path: { name: "build-box", accountId: "server-work" } },
		});

		rows = [...rows.map((row) => ({ ...row, limits: limits(100) })), apiKey];
		fireEvent.click(screen.getByRole("button", { name: "Refresh build-box" }));
		expect(await list.findByText("API key · Billed per token")).toBeInTheDocument();
		expect(list.getByText(/Codex CLI login · Signed in/)).toBeInTheDocument();
		expect(list.queryByRole("button", { name: "Add to server…" })).not.toBeInTheDocument();

		rows = rows.filter((row) => row.id !== apiKey.id);
		fireEvent.click(screen.getByRole("button", { name: "Refresh build-box" }));
		const add = await list.findByRole("button", { name: "Add to server…" });
		expect(list.getByText("All signed-in Codex accounts are out of usage.")).toBeInTheDocument();
		expect(get).toHaveBeenCalledWith("/api/v1/worker-hosts/{name}/accounts", expect.objectContaining({
			params: { path: { name: "build-box" }, query: { refresh: true } },
		}));
		fireEvent.click(add);
		const picker = within(await screen.findByRole("dialog", { name: "Add a Codex account to build-box" }));
		fireEvent.click(picker.getByRole("button", { name: "Cancel" }));

		fireEvent.click(list.getByRole("button", { name: "Remove Work" }));
		const dialog = within(await screen.findByRole("dialog", { name: "Remove Work from this server?" }));
		expect(dialog.getByText(/Agents using this account on build-box will stop/)).toBeInTheDocument();
		expect(remove).not.toHaveBeenCalled();
		fireEvent.click(dialog.getByRole("button", { name: "Remove account" }));
		await waitFor(() => expect(list.queryByText("Work")).not.toBeInTheDocument());
		expect(remove).toHaveBeenCalledWith("/api/v1/worker-hosts/{name}/accounts/{accountId}", {
			params: { path: { name: "build-box", accountId: "server-work" } },
		});

		server = host({ state: "unreachable" });
		fireEvent.click(screen.getByRole("button", { name: "Refresh build-box" }));
		await waitFor(() => expect(screen.getByTestId("server-state")).toHaveTextContent("Unreachable"));
		expect(screen.queryByRole("region", { name: "Codex accounts" })).not.toBeInTheDocument();
	});

	it("lists each server with its address, state and slots in use", async () => {
		listing([host({ liveWorkers: 2, workerLimit: 4 })]);
		renderSection();
		const row = await screen.findByTestId("server-row");
		expect(within(row).getByText("build-box")).toBeInTheDocument();
		expect(within(row).getByText("http://192.168.68.90:3011")).toBeInTheDocument();
		expect(within(row).getByTestId("server-state")).toHaveTextContent("Connected");
		expect(within(row).getByTestId("server-slots")).toHaveTextContent("2 of 4 workers in use");
		expect(within(row).queryByTestId("server-detail")).not.toBeInTheDocument();
	});

	it.each([
		["connected", "Connected"],
		["unreachable", "Unreachable"],
		["needs_sign_in", "Needs sign-in"],
		["needs_update", "Needs update"],
		["unknown", "Checking"],
	] as const)("labels the %s state", async (state, label) => {
		listing([host({ state })]);
		renderSection();
		const row = await screen.findByTestId("server-row");
		expect(row).toHaveAttribute("data-state", state);
		expect(within(row).getByTestId("server-state")).toHaveTextContent(label);
	});

	it.each([
		[undefined, null],
		["follows", null],
		["pending", "Its workers take this computer's usage-limit setting at the next check"],
		["needs_update", "This server's release follows only its own usage-limit setting; update it so its workers follow this computer's"],
	] as const)("shows the usage-limit setting state %s only when it needs attention", async (accountHandoff, text) => {
		listing([host({ accountHandoff })]);
		renderSection();
		const row = await screen.findByTestId("server-row");
		const line = within(row).queryByTestId("server-account-handoff");
		if (text === null) expect(line).not.toBeInTheDocument();
		else expect(line).toHaveTextContent(text);
	});

	it("names the missing sign-in", async () => {
		listing([host({ state: "needs_sign_in", stateReason: "Sign in to GitHub on the server" })]);
		renderSection();
		expect(await screen.findByTestId("server-detail")).toHaveTextContent("Sign in to GitHub on the server");
	});

	it("says why a server is unreachable", async () => {
		listing([host({ state: "unreachable", liveWorkers: 2, stateReason: "Could not reach the server at http://192.168.68.90:3011" })]);
		renderSection();
		expect(await screen.findByTestId("server-detail")).toHaveTextContent("Could not reach the server at http://192.168.68.90:3011");
		expect(screen.getByTestId("server-slots")).toHaveTextContent("Worker usage unavailable (server unreachable)");
		fireEvent.click(screen.getByRole("button", { name: "Edit build-box" }));
		expect(await screen.findByRole("dialog")).toHaveAccessibleDescription("Worker usage unavailable (server unreachable)");
	});

	it("updates automatic usage in the list and open details without changing draft settings", async () => {
		const capacity = {
			resources: { totalBytes: 32e9, availableBytes: 12e9, load5: 0, cpuCount: 8 },
			admittedLimit: 6,
		};
		const server = host({ limitMode: "auto", workerLimit: 12, liveWorkers: 3, capacity });
		listing([server]);
		const client = renderSection();
		expect(await screen.findByTestId("server-slots")).toHaveTextContent("3 of 6 workers in use");
		fireEvent.click(screen.getByRole("button", { name: "Edit build-box" }));
		const dialog = await screen.findByRole("dialog");
		expect(dialog).toHaveAccessibleDescription("3 of 6 workers in use");
		const retention = within(dialog).getByLabelText("Keep ended workers (days)");
		fireEvent.change(retention, { target: { value: "14" } });

		client.setQueryData(serversQueryKey, [{ ...server, liveWorkers: 0, capacity: { ...capacity, admittedLimit: 0 } }]);
		await waitFor(() => expect(dialog).toHaveAccessibleDescription("0 of 0 workers in use"));
		expect(screen.getByTestId("server-slots")).toHaveTextContent("0 of 0 workers in use");
		expect(retention).toHaveValue(14);

		client.setQueryData(serversQueryKey, [{ ...server, capacity: undefined }]);
		await waitFor(() => expect(dialog).toHaveAccessibleDescription("Workers in use: 3 (automatic limit unavailable)"));
	});

	it("says why a server is still being checked", async () => {
		listing([host({ state: "unknown", stateReason: "Could not verify the coding agent sign-in on the server" })]);
		renderSection();
		expect(await screen.findByTestId("server-detail")).toHaveTextContent("Could not verify the coding agent sign-in on the server");
	});

	it("shows no detail for a connected server", async () => {
		listing([host({ state: "connected" })]);
		renderSection();
		await screen.findByTestId("server-row");
		expect(screen.queryByTestId("server-detail")).not.toBeInTheDocument();
	});

	it("shows the update command ready to copy", async () => {
		const command = "curl -fsSL https://example.test/install.sh | bash -s -- --release v0.3.0";
		listing([host({ state: "needs_update", stateReason: "The server runs an older AO; update it", updateCommand: command, protocolVersion: 0 })]);
		const write = vi.spyOn(aoBridge.clipboard, "writeText").mockResolvedValue(undefined);
		renderSection();
		expect(await screen.findByTestId("server-detail")).toHaveTextContent("The server runs an older AO; update it");
		expect(screen.getByRole("textbox", { name: "Update command for build-box" })).toHaveValue(command);
		fireEvent.click(screen.getByRole("button", { name: "Copy command" }));
		await waitFor(() => expect(write).toHaveBeenCalledWith(command));
	});

	it("adds a server with its worker limit and warns about taking it over", async () => {
		const get = listing([]);
		const post = vi.spyOn(apiClient, "POST").mockResolvedValue({ data: { host: host() } } as never);
		renderSection();
		const form = await openAddForm();
		expect(form.getByText("Pairing takes this server over from any other computer it was paired with.")).toBeInTheDocument();
		expect(form.getByLabelText("Worker limit")).toHaveValue(3);
		fireEvent.change(form.getByLabelText("Worker limit"), { target: { value: "2" } });
		get.mockResolvedValue({ data: { hosts: [host({ workerLimit: 2 })] } } as never);
		fireEvent.click(form.getByRole("button", { name: "Add server" }));
		await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/worker-hosts", {
			body: { name: "build-box", url: "192.168.68.90:3011", password: "secret", workerLimit: 2 },
		}));
		await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
		expect(await screen.findByTestId("server-slots")).toHaveTextContent("1 of 2 workers");
	});

	it("prefills a paired server's limit and keeps it when the field is untouched", async () => {
		listing([host({ workerLimit: 4 })]);
		const post = vi.spyOn(apiClient, "POST").mockResolvedValue({ data: { host: host({ workerLimit: 4 }) } } as never);
		renderSection();
		const form = await openAddForm();
		expect(form.getByLabelText("Worker limit")).toHaveValue(4);
		fireEvent.click(form.getByRole("button", { name: "Add server" }));
		await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/worker-hosts", {
			body: { name: "build-box", url: "192.168.68.90:3011", password: "secret" },
		}));
	});

	it.each([
		["WORKER_HOST_PASSWORD_REJECTED", "Connection password", "The server rejected this password. Copy the Password line that ao remote --show-password prints on the server; a pairing code does not work here."],
		["WORKER_HOST_UNREACHABLE", "Address", "No AO server answered at this address. Check the address and that AO is running there."],
		["WORKER_HOST_IS_LOCAL", "Address", "This address is this computer. A server must be another machine."],
	])("shows %s next to the %s field", async (code, field, message) => {
		listing([]);
		vi.spyOn(apiClient, "POST").mockResolvedValue(apiError(code, "daemon wording"));
		renderSection();
		const form = await openAddForm();
		fireEvent.click(form.getByRole("button", { name: "Add server" }));
		const alert = await form.findByRole("alert");
		expect(alert).toHaveTextContent(message);
		const input = form.getByLabelText(field);
		expect(input).toHaveAttribute("aria-invalid", "true");
		expect(input.getAttribute("aria-describedby")).toContain(alert.id);
		// The dialog stays open with what was typed.
		expect(form.getByLabelText("Name")).toHaveValue("build-box");
	});

	it("shows other pairing failures in the daemon's words", async () => {
		listing([]);
		vi.spyOn(apiClient, "POST").mockResolvedValue(apiError("WORKER_HOST_ALREADY_PAIRED", "That server is already saved as lab"));
		renderSection();
		const form = await openAddForm();
		fireEvent.click(form.getByRole("button", { name: "Add server" }));
		expect(await form.findByRole("alert")).toHaveTextContent("That server is already saved as lab (WORKER_HOST_ALREADY_PAIRED)");
	});

	it("names ao remote --show-password in the password hint", async () => {
		listing([]);
		renderSection();
		const form = await openAddForm();
		expect(form.getByText("On the server (not this computer), run ao remote --show-password and copy its Password line. A pairing code won't work here.")).toBeInTheDocument();
		expect(form.queryByText(/remote-host status/)).not.toBeInTheDocument();
	});

	it("refuses a worker limit out of range before asking the daemon", async () => {
		listing([]);
		const post = vi.spyOn(apiClient, "POST");
		renderSection();
		const form = await openAddForm();
		fireEvent.change(form.getByLabelText("Worker limit"), { target: { value: "0" } });
		fireEvent.click(form.getByRole("button", { name: "Add server" }));
		expect(await form.findByRole("alert")).toHaveTextContent("Enter a whole number from 1 to 64.");
		expect(post).not.toHaveBeenCalled();
	});

	it("edits the worker limit, retention and idle-notice periods", async () => {
		const get = listing([host()]);
		const patch = vi.spyOn(apiClient, "PATCH").mockResolvedValue({ data: { host: host({ workerLimit: 2 }) } } as never);
		renderSection();
		fireEvent.click(await screen.findByRole("button", { name: "Edit build-box" }));
		const form = within(await screen.findByRole("dialog"));
		expect(screen.getByRole("dialog")).toHaveAccessibleDescription("1 of 3 workers in use");
		expect(form.getByLabelText("Worker limit")).toHaveValue(3);
		fireEvent.change(form.getByLabelText("Worker limit"), { target: { value: "2" } });
		fireEvent.change(form.getByLabelText("Keep ended workers (days)"), { target: { value: "14" } });
		fireEvent.change(form.getByLabelText("Idle notice (minutes)"), { target: { value: "60" } });
		get.mockResolvedValue({ data: { hosts: [host({ workerLimit: 2 })] } } as never);
		fireEvent.click(form.getByRole("button", { name: "Save" }));
		await waitFor(() => expect(patch).toHaveBeenCalledWith("/api/v1/worker-hosts/{name}", {
			params: { path: { name: "build-box" } },
			body: { workerLimit: 2, retentionDays: 14, idleNoticeMinutes: 60 },
		}));
		await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
		expect(await screen.findByTestId("server-slots")).toHaveTextContent("1 of 2 workers");
	});

	it("puts a refused setting next to its field", async () => {
		listing([host()]);
		vi.spyOn(apiClient, "PATCH").mockResolvedValue(apiError("WORKER_HOST_SETTINGS_INVALID", "retentionDays must be between 1 and 3650", { field: "retentionDays" }));
		renderSection();
		fireEvent.click(await screen.findByRole("button", { name: "Edit build-box" }));
		const form = within(await screen.findByRole("dialog"));
		fireEvent.click(form.getByRole("button", { name: "Save" }));
		expect(await form.findByRole("alert")).toHaveTextContent("retentionDays must be between 1 and 3650");
		expect(form.getByLabelText("Keep ended workers (days)")).toHaveAttribute("aria-invalid", "true");
	});

	it("lists the live workers when removing a server is refused", async () => {
		listing([host()]);
		const del = vi.spyOn(apiClient, "DELETE").mockResolvedValue(apiError("WORKER_HOST_HAS_LIVE_WORKERS", "Server build-box still has 2 live workers", {
			host: "build-box",
			liveWorkers: 2,
			starting: 1,
			unreachable: true,
			workers: [{ id: "build-box-app-1", name: "Fix login", projectId: "app" }, { id: "build-box-app-2", projectId: "app" }],
		}));
		renderSection();
		fireEvent.click(await screen.findByRole("button", { name: "Remove build-box" }));
		const dialog = within(await screen.findByRole("dialog"));
		expect(dialog.getByText("Remove build-box?")).toBeInTheDocument();
		expect(dialog.getByText(/switch back to This Mac/)).toBeInTheDocument();
		fireEvent.click(dialog.getByRole("button", { name: "Remove" }));
		await waitFor(() => expect(del).toHaveBeenCalledWith("/api/v1/worker-hosts/{name}", { params: { path: { name: "build-box" } } }));
		const live = await dialog.findByTestId("server-live-workers");
		expect(live).toHaveTextContent("build-box still runs these workers. Stop each one, or wait for it to finish, then remove the server.");
		expect(within(live).getAllByRole("listitem").map((item) => item.textContent)).toEqual(["build-box-app-1 · Fix login", "build-box-app-2"]);
		expect(live).toHaveTextContent("1 more worker is being started.");
		expect(live).toHaveTextContent("The server cannot be reached right now, so this is what it last reported. If the machine is gone for good, use Forget server instead.");
		// The dialog stays open so the removal can be tried again once they stop.
		expect(dialog.getByRole("button", { name: "Remove" })).toBeEnabled();
		expect(screen.getByTestId("server-row")).toBeInTheDocument();
	});

	it("resets a project's copy on a server, listing the workers that block it first", async () => {
		listing([host({ projects: ["app", "web"] })]);
		const post = vi
			.spyOn(apiClient, "POST")
			.mockResolvedValueOnce(apiError("WORKER_HOST_PROJECT_HAS_LIVE_WORKERS", "Server build-box still runs a worker of this project", {
				host: "build-box",
				hostProjectId: "build-box-app",
				starting: 0,
				unreachable: false,
				workers: [{ id: "build-box-app-1", name: "Fix login", projectId: "app" }],
			}))
			.mockResolvedValueOnce({ data: { host: "build-box", projectId: "app", hostProjectId: "build-box-app", unregistered: true, removedFolder: true } } as never);
		renderSection();
		fireEvent.click(await screen.findByRole("button", { name: "Reset a project copy on build-box" }));
		const dialog = within(await screen.findByRole("dialog"));
		expect(dialog.getByText("Reset a project copy on build-box?")).toBeInTheDocument();
		expect(dialog.getByTestId("reset-project-select")).toHaveTextContent("app");
		fireEvent.click(dialog.getByRole("button", { name: "Reset copy" }));
		const route = "/api/v1/worker-hosts/{name}/projects/{projectId}/reset";
		await waitFor(() => expect(post).toHaveBeenCalledWith(route, { params: { path: { name: "build-box", projectId: "app" } } }));
		const live = await dialog.findByTestId("reset-project-live-workers");
		expect(live).toHaveTextContent("build-box still runs workers of this project.");
		expect(within(live).getAllByRole("listitem").map((item) => item.textContent)).toEqual(["build-box-app-1 · Fix login"]);
		fireEvent.click(dialog.getByRole("button", { name: "Reset copy" }));
		await waitFor(() => expect(post).toHaveBeenCalledTimes(2));
		await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
	});

	it("lists the unpushed branches that block a project reset", async () => {
		listing([host({ projects: ["app"] })]);
		vi.spyOn(apiClient, "POST").mockResolvedValue(apiError("WORKER_HOST_PROJECT_HAS_UNPUSHED_BRANCHES", "Server build-box refused to reset project build-box-app", {
			host: "build-box",
			hostProjectId: "build-box-app",
			branches: [{ branch: "ao/build-box-app-1", reason: "2 commits on no remote", sessions: ["build-box-app-1"] }, { branch: "main", reason: "1 commits on no remote" }],
		}));
		renderSection();
		fireEvent.click(await screen.findByRole("button", { name: "Reset a project copy on build-box" }));
		const dialog = within(await screen.findByRole("dialog"));
		fireEvent.click(dialog.getByRole("button", { name: "Reset copy" }));
		const unpushed = await dialog.findByTestId("reset-project-unpushed");
		expect(unpushed).toHaveTextContent("These branches in build-box's copy have commits that are on no remote");
		expect(within(unpushed).getAllByRole("listitem").map((item) => item.textContent)).toEqual(["ao/build-box-app-1 · build-box-app-1", "main"]);
		expect(dialog.getByRole("button", { name: "Reset copy" })).toBeEnabled();
	});

	it("offers no project reset on a server with no project copies", async () => {
		listing([host()]);
		renderSection();
		await screen.findByTestId("server-row");
		expect(screen.queryByRole("button", { name: "Reset a project copy on build-box" })).not.toBeInTheDocument();
	});

	it("removes a server with no live workers", async () => {
		const get = listing([host({ liveWorkers: 0 })]);
		const del = vi.spyOn(apiClient, "DELETE").mockResolvedValue({ data: undefined, response: new Response(null, { status: 204 }) } as never);
		renderSection();
		fireEvent.click(await screen.findByRole("button", { name: "Remove build-box" }));
		const dialog = within(await screen.findByRole("dialog"));
		get.mockResolvedValue({ data: { hosts: [] } } as never);
		fireEvent.click(dialog.getByRole("button", { name: "Remove" }));
		await waitFor(() => expect(del).toHaveBeenCalledTimes(1));
		await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
		expect(await screen.findByTestId("servers-empty")).toBeInTheDocument();
	});

	it("shows any other removal failure in the daemon's words", async () => {
		listing([host()]);
		vi.spyOn(apiClient, "DELETE").mockResolvedValue(apiError("WORKER_HOST_NOT_FOUND", "Unknown worker host"));
		renderSection();
		fireEvent.click(await screen.findByRole("button", { name: "Remove build-box" }));
		const dialog = within(await screen.findByRole("dialog"));
		fireEvent.click(dialog.getByRole("button", { name: "Remove" }));
		expect(await dialog.findByRole("alert")).toHaveTextContent("Unknown worker host");
		expect(dialog.queryByTestId("server-live-workers")).not.toBeInTheDocument();
	});

	function listingWithSessions(hosts: WorkerHost[], sessions: unknown[]) {
		return vi.spyOn(apiClient, "GET").mockImplementation(((path: string) =>
			Promise.resolve(path === "/api/v1/sessions" ? { data: { sessions } } : { data: { hosts } })) as never);
	}

	it("refreshes one server now, with a spinner until the new state arrives", async () => {
		listing([host({ state: "needs_sign_in", stateReason: "Sign in to GitHub on the server" })]);
		let answer: (value: unknown) => void = () => {};
		const post = vi.spyOn(apiClient, "POST").mockReturnValue(new Promise((resolve) => (answer = resolve)) as never);
		renderSection();
		const button = await screen.findByRole("button", { name: "Refresh build-box" });
		fireEvent.click(button);
		const busy = await screen.findByRole("button", { name: "Refreshing build-box" });
		expect(busy).toBeDisabled();
		expect(busy).toHaveAttribute("aria-busy", "true");
		expect(post).toHaveBeenCalledWith("/api/v1/worker-hosts/{name}/refresh", { params: { path: { name: "build-box" } } });
		answer({ data: { host: host({ state: "connected", liveWorkers: 2 }) } });
		const row = await screen.findByTestId("server-row");
		await waitFor(() => expect(within(row).getByTestId("server-state")).toHaveTextContent("Connected"));
		expect(within(row).getByTestId("server-slots")).toHaveTextContent("2 of 3 workers");
		expect(screen.getByRole("button", { name: "Refresh build-box" })).not.toBeDisabled();
	});

	it("shows why a refresh failed on the server's row", async () => {
		listing([host()]);
		vi.spyOn(apiClient, "POST").mockResolvedValue(apiError("WORKER_HOST_NOT_FOUND", "Unknown worker host"));
		renderSection();
		fireEvent.click(await screen.findByRole("button", { name: "Refresh build-box" }));
		const error = await screen.findByTestId("server-refresh-error");
		expect(error).toHaveAttribute("role", "alert");
		expect(error).toHaveTextContent("Could not refresh: Unknown worker host");
	});

	it("refreshes every server with Refresh all", async () => {
		listing([host(), host({ name: "lab", hostId: "host-2", state: "unreachable", stateReason: "Could not reach the server" })]);
		const post = vi.spyOn(apiClient, "POST").mockResolvedValue({
			data: { hosts: [host({ liveWorkers: 3 }), host({ name: "lab", hostId: "host-2", state: "connected" })] },
		} as never);
		renderSection();
		fireEvent.click(await screen.findByRole("button", { name: "Refresh all" }));
		await waitFor(() => expect(screen.getAllByTestId("server-state").map((cell) => cell.textContent)).toEqual(["Connected", "Connected"]));
		expect(post).toHaveBeenCalledWith("/api/v1/worker-hosts/refresh");
		expect(screen.getAllByTestId("server-slots")[0]).toHaveTextContent("3 of 3 workers");
	});

	it("offers no Refresh all with no server", async () => {
		listing([]);
		renderSection();
		await screen.findByTestId("servers-empty");
		expect(screen.queryByTestId("servers-refresh-all")).not.toBeInTheDocument();
	});

	it("lists each missing sign-in with the command that fixes it on the server", async () => {
		listing([
			host({
				state: "needs_sign_in",
				stateReason: "Sign in to GitHub and a coding agent (Claude Code or Codex) on the server",
				signIns: [
					{ id: "github", label: "GitHub", state: "signed_out", fix: "gh auth login" },
					{ id: "claude-code", label: "Claude Code", state: "signed_out", fix: "claude auth login" },
					{ id: "codex", label: "Codex", state: "signed_out", fix: "codex login --device-auth" },
					{ id: "aider", label: "Aider", state: "unknown" },
				],
			}),
		]);
		renderSection();
		const signIns = await screen.findByTestId("server-sign-ins");
		expect(within(signIns).getAllByTestId("server-sign-in")).toHaveLength(3);
		expect(within(signIns).getByLabelText("Command that signs in to GitHub on build-box")).toHaveValue("gh auth login");
		expect(within(signIns).getByLabelText("Command that signs in to Claude Code on build-box")).toHaveValue("claude auth login");
		expect(within(signIns).getByLabelText("Command that signs in to Codex on build-box")).toHaveValue("codex login --device-auth");
		expect(signIns).toHaveTextContent("One signed-in coding agent is enough.");
		expect(screen.queryByTestId("server-detail")).not.toBeInTheDocument();
	});

	it("signs a server in to Codex from here with the server's own device code", async () => {
		const signedOut = host({
			state: "needs_sign_in",
			signIns: [
				{ id: "claude-code", label: "Claude Code", state: "signed_out", fix: "claude auth login" },
				{ id: "codex", label: "Codex", state: "signed_out", fix: "codex login --device-auth" },
			],
		});
		const started = { id: "op-1", host: "build-box", agentId: "codex", status: "running", expiresAt: "2026-12-21T18:00:00Z" };
		const printed = { ...started, loginUrl: "https://auth.openai.com/codex/device", deviceCode: "ABCD-1234" };
		const done = { ...started, status: "succeeded", server: host({ state: "connected" }) };
		let polls = 0;
		vi.spyOn(apiClient, "GET").mockImplementation((async (path: string) =>
			path.endsWith("/sign-in/{operationId}") ? { data: ++polls === 1 ? printed : done } : { data: { hosts: [signedOut] } }) as never);
		const post = vi.spyOn(apiClient, "POST").mockResolvedValue({ data: started } as never);
		const open = vi.spyOn(aoBridge.app, "openExternal").mockResolvedValue(undefined as never);
		renderSection();
		const buttons = await screen.findAllByTestId("server-sign-in-here");
		expect(buttons).toHaveLength(1);
		fireEvent.click(screen.getByRole("button", { name: "Sign build-box in to Codex from this computer" }));
		expect(post).toHaveBeenCalledWith("/api/v1/worker-hosts/{name}/agents/{agent}/sign-in", { params: { path: { name: "build-box", agent: "codex" } } });
		expect(await screen.findByTestId("server-sign-in-code", {}, { timeout: 4000 })).toHaveTextContent("ABCD-1234");
		expect(open).toHaveBeenCalledTimes(1);
		expect(open).toHaveBeenCalledWith("https://auth.openai.com/codex/device");
		expect(await screen.findByText("build-box is signed in to Codex.", {}, { timeout: 4000 })).toBeInTheDocument();
		expect(open).toHaveBeenCalledTimes(1);
		await waitFor(() => expect(screen.getByTestId("server-state")).toHaveTextContent("Connected"));
	});

	it("keeps the reason when the server sent no sign-in list", async () => {
		listing([host({ state: "needs_sign_in", stateReason: "Sign in to GitHub on the server" })]);
		renderSection();
		expect(await screen.findByTestId("server-detail")).toHaveTextContent("Sign in to GitHub on the server");
		expect(screen.queryByTestId("server-sign-ins")).not.toBeInTheDocument();
	});

	it("offers Forget server only for an unreachable server", async () => {
		listing([host({ name: "up", state: "connected" }), host({ name: "gone", state: "unreachable" })]);
		renderSection();
		await screen.findAllByTestId("server-row");
		expect(screen.getByRole("button", { name: "Forget gone" })).toBeInTheDocument();
		expect(screen.queryByRole("button", { name: "Forget up" })).not.toBeInTheDocument();
	});

	it("forgets an unreachable server after listing the workers it drops", async () => {
		const get = listingWithSessions([host({ state: "unreachable" })], [
			{ id: "build-box-app-1", displayName: "Fix login", workerHost: { name: "build-box", state: "unreachable" } },
			{ id: "lab-app-1", displayName: "Other", workerHost: { name: "lab", state: "connected" } },
			{ id: "app-3", displayName: "Local" },
		]);
		const del = vi.spyOn(apiClient, "DELETE").mockResolvedValue({ data: undefined, response: new Response(null, { status: 204 }) } as never);
		renderSection();
		fireEvent.click(await screen.findByRole("button", { name: "Forget build-box" }));
		const dialog = within(await screen.findByRole("dialog"));
		expect(dialog.getByText("Forget build-box?")).toBeInTheDocument();
		expect(dialog.getByText(/Anything still running on that machine is left as is/)).toBeInTheDocument();
		const workers = await dialog.findByTestId("server-forget-workers");
		await waitFor(() => expect(within(workers).getAllByRole("listitem").map((item) => item.textContent)).toEqual(["build-box-app-1 · Fix login"]));
		expect(get).toHaveBeenCalledWith("/api/v1/sessions", { params: { query: { active: true, kind: "worker" } } });
		fireEvent.click(dialog.getByRole("button", { name: "Forget server" }));
		await waitFor(() => expect(del).toHaveBeenCalledWith("/api/v1/worker-hosts/{name}", { params: { path: { name: "build-box" }, query: { forget: true } } }));
		await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
	});

	it("says when the daemon refuses to forget a server that answers", async () => {
		listingWithSessions([host({ state: "unreachable" })], []);
		vi.spyOn(apiClient, "DELETE").mockResolvedValue(apiError("WORKER_HOST_REACHABLE", "Server build-box can be reached, so it is not forgotten"));
		renderSection();
		fireEvent.click(await screen.findByRole("button", { name: "Forget build-box" }));
		const dialog = within(await screen.findByRole("dialog"));
		expect(await dialog.findByText("This computer has no live workers recorded on this server.")).toBeInTheDocument();
		fireEvent.click(dialog.getByRole("button", { name: "Forget server" }));
		expect(await dialog.findByRole("alert")).toHaveTextContent("Server build-box can be reached, so it is not forgotten");
	});

	describe("Keep servers updated", () => {
		it("turns the global setting on", async () => {
			vi.spyOn(apiClient, "GET").mockImplementation(((path: string) =>
				Promise.resolve(path === "/api/v1/worker-host-settings" ? { data: { autoUpdate: false } } : { data: { hosts: [host()] } })) as never);
			const patch = vi.spyOn(apiClient, "PATCH").mockResolvedValue({ data: { autoUpdate: true } } as never);
			renderSection();
			const toggle = await screen.findByRole("switch", { name: "Keep servers updated" });
			await waitFor(() => expect(toggle).not.toBeDisabled());
			expect(toggle).toHaveAttribute("aria-checked", "false");
			fireEvent.click(toggle);
			await waitFor(() => expect(patch).toHaveBeenCalledWith("/api/v1/worker-host-settings", { body: { autoUpdate: true } }));
			await waitFor(() => expect(toggle).toHaveAttribute("aria-checked", "true"));
		});

		it("shows when the server last updated and why an automatic update is retrying", async () => {
			listing([host({
				lastUpdatedAt: "2026-12-10T12:00:00Z",
				lastUpdatedTo: "0.3.3",
				autoUpdateStatus: { state: "retrying", message: "SHA-256 mismatch", failures: 1, nextAttemptAt: "2026-12-11T12:05:00Z" },
			})]);
			renderSection();
			expect(await screen.findByTestId("server-last-updated")).toHaveTextContent("Last updated to 0.3.3 on");
			expect(screen.getByTestId("server-auto-update-status")).toHaveTextContent("Automatic update failed: SHA-256 mismatch. Next try");
			expect(screen.getByTestId("server-auto-update-status")).toHaveAttribute("role", "alert");
		});

		it("says to update this computer when the server is newer", async () => {
			listing([host({ autoUpdateStatus: { state: "newer", message: "Server build-box runs 0.4.0, newer than this computer's 0.3.4. It is not downgraded; update Orchestrator on this computer instead." } })]);
			renderSection();
			expect(await screen.findByTestId("server-auto-update-status")).toHaveTextContent("update Orchestrator on this computer instead");
		});
	});

	describe("Update server", () => {
		it("offers the update in the needs-update notice", async () => {
			listing([host({ state: "needs_update", stateReason: "The server speaks an older protocol", protocolVersion: 0, updateAvailable: true, updateCommand: "curl … | bash" })]);
			renderSection();
			const row = await screen.findByTestId("server-row");
			const button = within(row).getByRole("button", { name: "Update server build-box" });
			// In the notice, below the reason, not among the row actions.
			expect(within(row).getByTestId("server-detail").parentElement).toContainElement(button);
			expect(within(row).getAllByRole("button", { name: "Update server build-box" })).toHaveLength(1);
		});

		it("offers the update to a connected server on an older release, and shows its release", async () => {
			listing([host({ version: "0.3.2", updateAvailable: true })]);
			renderSection();
			const row = await screen.findByTestId("server-row");
			expect(within(row).getByTestId("server-release")).toHaveTextContent("Release 0.3.2");
			expect(within(row).getByRole("button", { name: "Update server build-box" })).toBeInTheDocument();
		});

		it("offers nothing to a server on this computer's release", async () => {
			listing([host({ version: "0.3.3" })]);
			renderSection();
			const row = await screen.findByTestId("server-row");
			expect(within(row).queryByRole("button", { name: "Update server build-box" })).not.toBeInTheDocument();
		});

		it("starts the update and shows its progress instead of the button", async () => {
			const get = listing([host({ version: "0.3.2", updateAvailable: true })]);
			const post = vi.spyOn(apiClient, "POST").mockImplementation((async () => {
				get.mockResolvedValue({
					data: { hosts: [host({ version: "0.3.2", updateAvailable: true, update: { state: "updating", from: "0.3.2", to: "0.3.3", path: "endpoint", message: "Waiting for the server to restart", startedAt: "2026-12-11T22:00:00Z" } })] },
				} as never);
				return { data: { host: host() } };
			}) as never);
			renderSection();
			fireEvent.click(await screen.findByRole("button", { name: "Update server build-box" }));
			const dialog = await screen.findByRole("dialog");
			expect(within(dialog).getByText("Update build-box?")).toBeInTheDocument();
			fireEvent.click(within(dialog).getByRole("button", { name: "Update server" }));
			await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
			expect(post).toHaveBeenCalledWith("/api/v1/worker-hosts/{name}/update", { params: { path: { name: "build-box" } }, body: {} });
			const note = await screen.findByTestId("server-update");
			expect(note).toHaveTextContent("Updating to 0.3.3…");
			expect(note).toHaveTextContent("Waiting for the server to restart");
			expect(screen.queryByRole("button", { name: "Update server build-box" })).not.toBeInTheDocument();
		});

		it("shows why an update failed, with the log tail", async () => {
			listing([
				host({
					version: "0.3.2",
					updateAvailable: true,
					update: { state: "failed", from: "0.3.2", to: "0.3.3", path: "bootstrap", message: "SHA-256 mismatch", logTail: ["==> Downloading", "error: SHA-256 mismatch"], startedAt: "2026-12-11T22:00:00Z", finishedAt: "2026-12-11T22:01:00Z" },
				}),
			]);
			renderSection();
			const note = await screen.findByTestId("server-update");
			expect(note).toHaveAttribute("role", "alert");
			expect(note).toHaveTextContent("Update to 0.3.3 failed: SHA-256 mismatch");
			expect(within(note).getByLabelText("Update log for build-box")).toHaveTextContent("error: SHA-256 mismatch");
			// It can be tried again.
			expect(screen.getByRole("button", { name: "Update server build-box" })).toBeInTheDocument();
		});

		it("notes a finished update with the new release", async () => {
			const finishedAt = new Date().toISOString();
			listing([host({ version: "0.3.3", update: { state: "succeeded", from: "0.3.2", to: "0.3.3", path: "endpoint", startedAt: finishedAt, finishedAt } })]);
			renderSection();
			expect(await screen.findByTestId("server-update")).toHaveTextContent("Updated to 0.3.3");
		});

		it("lists the sessions a restart would stop and can update anyway", async () => {
			listing([host({ version: "0.3.2", updateAvailable: true })]);
			const post = vi
				.spyOn(apiClient, "POST")
				.mockResolvedValueOnce(apiError("WORKER_HOST_UPDATE_WOULD_STOP_WORKERS", "Restarting server build-box would stop its running sessions", { sessions: ["build-box-app-1", "build-box-app-2"] }))
				.mockResolvedValueOnce({ data: { host: host() } } as never);
			renderSection();
			fireEvent.click(await screen.findByRole("button", { name: "Update server build-box" }));
			const dialog = await screen.findByRole("dialog");
			fireEvent.click(within(dialog).getByRole("button", { name: "Update server" }));
			const stops = await within(dialog).findByTestId("server-update-stops");
			expect(stops).toHaveTextContent("build-box-app-1");
			expect(stops).toHaveTextContent("build-box-app-2");
			fireEvent.click(within(dialog).getByRole("button", { name: "Update anyway" }));
			await waitFor(() => expect(post).toHaveBeenCalledTimes(2));
			expect(post).toHaveBeenLastCalledWith("/api/v1/worker-hosts/{name}/update", { params: { path: { name: "build-box" } }, body: { force: true } });
		});

		it("says why the update did not start", async () => {
			listing([host({ version: "0.3.2", updateAvailable: true })]);
			vi.spyOn(apiClient, "POST").mockResolvedValue(apiError("WORKER_HOST_UPDATE_UNSUPPORTED", "Server build-box was not installed as a service"));
			renderSection();
			fireEvent.click(await screen.findByRole("button", { name: "Update server build-box" }));
			const dialog = await screen.findByRole("dialog");
			fireEvent.click(within(dialog).getByRole("button", { name: "Update server" }));
			expect(await within(dialog).findByText("Server build-box was not installed as a service")).toBeInTheDocument();
		});
	});
});

/**
 * The request path the Add dialog really takes: the shared API client sends
 * it through fetch to the daemon, and the daemon's wire answer comes back to
 * the dialog (#135). Only the network is faked.
 */
describe("ServersSection request path", () => {
	const daemon = "http://127.0.0.1:3712";
	afterEach(() => {
		vi.unstubAllGlobals();
		vi.restoreAllMocks();
		setApiBaseUrl(null);
	});

	function wire(status: number, body: unknown) {
		return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
	}

	function daemonAnswering(pair: () => Response) {
		const requests: Request[] = [];
		const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
			const request = new Request(input, init);
			requests.push(request);
			if (request.method === "GET") return wire(200, { hosts: [] });
			return pair();
		});
		vi.stubGlobal("fetch", fetchMock);
		setApiBaseUrl(daemon);
		return requests;
	}

	async function submit() {
		renderSection();
		const form = await openAddForm();
		fireEvent.click(form.getByRole("button", { name: "Add server" }));
		return form;
	}

	it("posts the body the daemon's pair route takes to the local daemon", async () => {
		const requests = daemonAnswering(() => wire(201, { host: host() }));
		await submit();
		await waitFor(() => expect(requests.some((r) => r.method === "POST")).toBe(true));
		const post = requests.find((r) => r.method === "POST")!;
		expect(post.url).toBe(`${daemon}/api/v1/worker-hosts`);
		expect(post.headers.get("Content-Type")).toContain("application/json");
		// No credential header: the daemon's loopback API takes none, and the
		// password travels only in the body, as the CLI sends it.
		expect(post.headers.get("Authorization")).toBeNull();
		// The limit was left as it is, so none is sent: the daemon gives a new
		// server its default and a paired one keeps its own.
		expect(JSON.parse(await post.text())).toEqual({ name: "build-box", url: "192.168.68.90:3011", password: "secret" });
		await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
	});

	it("shows a rejected password only for the host's own wrong-password answer", async () => {
		daemonAnswering(() => wire(400, {
			error: "bad_request", code: "WORKER_HOST_PASSWORD_REJECTED", message: "The host rejected the connection password.",
			details: { field: "password", hostStatus: 401, hostCode: "BAD_PASSWORD" },
		}));
		const form = await submit();
		expect(await form.findByRole("alert")).toHaveTextContent("The server rejected this password.");
		expect(form.getByLabelText("Connection password")).toHaveAttribute("aria-invalid", "true");
	});

	it.each([
		[503, "Pairing failed: worker host answered 403 REMOTE_HOST_ACCOUNT_TOKEN: connection password required", "unavailable", 403, "REMOTE_HOST_ACCOUNT_TOKEN"],
		[503, "Pairing failed: worker host answered 401 DEVICE_CREDENTIAL_REQUIRED: this host no longer accepts the pairing password; pair this device again", "unavailable", 401, "DEVICE_CREDENTIAL_REQUIRED"],
		[429, "Pairing failed: worker host answered 429 LOCKED_OUT: too many failed attempts; try again shortly", "too_many_requests", 429, "LOCKED_OUT"],
	])("shows any other refusal (%i) with its code and reason, not as a rejected password", async (status, message, kind, hostStatus, hostCode) => {
		daemonAnswering(() => wire(status, { error: kind, code: "WORKER_HOST_PAIRING_FAILED", message, details: { hostStatus, hostCode } }));
		const form = await submit();
		const alert = await form.findByRole("alert");
		expect(alert).toHaveTextContent(`${message} (WORKER_HOST_PAIRING_FAILED)`);
		expect(alert).not.toHaveTextContent("rejected this password");
		expect(form.getByLabelText("Connection password")).not.toHaveAttribute("aria-invalid");
	});
});

describe("serverSetupCommand", () => {
	it("runs this fork's setup script from the tag of this computer's release", () => {
		expect(serverSetupCommand("0.3.19")).toBe(
			"curl -fsSL https://raw.githubusercontent.com/biz-direct/agent-orchestrator/v0.3.19/scripts/provision-worker-host.sh | bash -s -- --version 0.3.19",
		);
		expect(serverSetupCommand("v1.2.3-rc.1")).toContain("/v1.2.3-rc.1/scripts/provision-worker-host.sh | bash -s -- --version 1.2.3-rc.1");
		expect(serverSetupCommand(undefined)).toBeNull();
		expect(serverSetupCommand("dev; rm -rf /")).toBeNull();
	});
});
