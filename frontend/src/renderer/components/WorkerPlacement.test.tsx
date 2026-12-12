import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { apiClient } from "../lib/api-client";
import type { WorkerHost } from "./settings/ServersSection";
import { TooltipProvider } from "./ui/tooltip";
import { GlobalWorkerPlacementSection, ProjectWorkerPlacementSettings, RunsOnPicker } from "./WorkerPlacement";

vi.mock("../lib/platform", async (importOriginal) => ({
	...(await importOriginal<typeof import("../lib/platform")>()),
	isMacPlatform: () => true,
}));

function host(overrides: Partial<WorkerHost> = {}): WorkerHost {
	return {
		name: "build-box",
		url: "http://192.168.68.90:3011",
		hostId: "host-1",
		addedAt: "2026-12-10T10:00:00Z",
		state: "connected",
		liveWorkers: 0,
		workerLimit: 3,
		retentionDays: 30,
		idleNoticeMinutes: 120,
		protocolVersion: 1,
		updateAvailable: false,
		autoUpdate: "default",
		...overrides,
	};
}

type Placement = { runsOn: string; workerHost?: string; reason: string };

/** Answers the daemon's placement routes; records every resolve query. */
function daemon({ hosts, settings = { default: "local", projects: [] }, resolve = { runsOn: "local", reason: "global" } }: {
	hosts: WorkerHost[];
	settings?: { default: string; defaultPool?: string[]; projects: { projectId: string; runsOn: string; pool?: string[] }[] };
	resolve?: Placement | ((query: Record<string, unknown>) => Placement);
}) {
	const resolveQueries: Record<string, unknown>[] = [];
	const get = vi.spyOn(apiClient, "GET").mockImplementation((async (path: string, init?: { params?: { query?: Record<string, unknown> } }) => {
		switch (path) {
			case "/api/v1/worker-hosts":
				return { data: { hosts } };
			case "/api/v1/worker-placement":
				return { data: settings };
			case "/api/v1/worker-placement/resolve": {
				const query = init?.params?.query ?? {};
				resolveQueries.push(query);
				return { data: typeof resolve === "function" ? resolve(query) : resolve };
			}
			default:
				throw new Error(`unexpected GET ${path}`);
		}
	}) as never);
	const put = vi.spyOn(apiClient, "PUT").mockImplementation((async (_path: string, init: { body: { runsOn: string; pool?: string[] } }) => ({
		data: { ...settings, default: init.body.runsOn, defaultPool: init.body.pool },
	})) as never);
	return { get, put, resolveQueries };
}

function renderWith(node: ReactNode) {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	return render(
		<QueryClientProvider client={client}>
			<TooltipProvider>{node}</TooltipProvider>
		</QueryClientProvider>,
	);
}

describe("worker placement controls", () => {
	afterEach(() => vi.restoreAllMocks());

	describe("with no server registered", () => {
		it("the global setting does not appear", () => {
			const { get } = daemon({ hosts: [] });
			const { container } = renderWith(<GlobalWorkerPlacementSection hosts={[]} />);
			expect(container).toBeEmptyDOMElement();
			expect(get).not.toHaveBeenCalled();
		});

		it("the project setting does not appear", async () => {
			const { get } = daemon({ hosts: [] });
			const { container } = renderWith(<ProjectWorkerPlacementSettings projectId="ao" />);
			await waitFor(() => expect(get).toHaveBeenCalledWith("/api/v1/worker-hosts"));
			expect(container).toBeEmptyDOMElement();
			expect(get.mock.calls.map((call) => (call as unknown[])[0])).toEqual(["/api/v1/worker-hosts"]);
		});

		it("the composer shows no Runs on control", async () => {
			const { get } = daemon({ hosts: [] });
			const { container } = renderWith(<RunsOnPicker projectId="ao" onPick={() => undefined} />);
			await waitFor(() => expect(get).toHaveBeenCalledWith("/api/v1/worker-hosts"));
			expect(container).toBeEmptyDOMElement();
			expect(get.mock.calls.map((call) => (call as unknown[])[0])).toEqual(["/api/v1/worker-hosts"]);
		});
	});

	describe("global setting", () => {
		it("lists This Mac and every server, naming a server that takes no work and why", async () => {
			const hosts = [host(), host({ name: "old-box", state: "unreachable" })];
			daemon({ hosts });
			renderWith(<GlobalWorkerPlacementSection hosts={hosts} />);
			const trigger = await screen.findByRole("button", { name: "Development work runs on" });
			await waitFor(() => expect(trigger).toHaveTextContent("This Mac"));
			await userEvent.click(trigger);
			expect(screen.getByRole("menuitem", { name: "This Mac" })).toBeInTheDocument();
			expect(screen.getByRole("menuitem", { name: "build-box" })).toBeInTheDocument();
			// A choice that persists may name a server that is down for now.
			expect(screen.getByRole("menuitem", { name: "old-box · Unreachable" })).not.toHaveAttribute("aria-disabled", "true");
		});

		it("saves the choice", async () => {
			const hosts = [host()];
			const { put } = daemon({ hosts });
			renderWith(<GlobalWorkerPlacementSection hosts={hosts} />);
			await userEvent.click(await screen.findByRole("button", { name: "Development work runs on" }));
			await userEvent.click(screen.getByRole("menuitem", { name: "build-box" }));
			await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/worker-placement/default", { body: { runsOn: "build-box" } }));
		});

		it("says when the chosen server cannot take work", async () => {
			const hosts = [host({ state: "needs_sign_in", stateReason: "Sign in to GitHub on the server" })];
			daemon({ hosts, settings: { default: "build-box", projects: [] } });
			renderWith(<GlobalWorkerPlacementSection hosts={hosts} />);
			expect(await screen.findByText("build-box takes no new work right now (Needs sign-in). Sign in to GitHub on the server")).toBeInTheDocument();
		});
	});

	describe("project setting", () => {
		it("can follow the global default, run here, or pick a server", async () => {
			const { put } = daemon({ hosts: [host()], settings: { default: "build-box", projects: [] }, resolve: { runsOn: "build-box", workerHost: "build-box", reason: "global" } });
			renderWith(<ProjectWorkerPlacementSettings projectId="ao" />);
			const trigger = await screen.findByRole("button", { name: "Development work runs on" });
			await waitFor(() => expect(trigger).toHaveTextContent("Global default (build-box)"));
			await userEvent.click(trigger);
			expect(screen.getByRole("menuitem", { name: "This Mac" })).toBeInTheDocument();
			await userEvent.click(screen.getByRole("menuitem", { name: "This Mac" }));
			await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/worker-placement/projects/{projectId}", { params: { path: { projectId: "ao" } }, body: { runsOn: "local" } }));
		});

		it("disables servers for a project a server cannot clone, with the reason", async () => {
			daemon({ hosts: [host()], resolve: { runsOn: "local", reason: "no_origin" } });
			renderWith(<ProjectWorkerPlacementSettings projectId="ao" />);
			expect(await screen.findByText("Servers can't clone a project with no git origin")).toBeInTheDocument();
			await userEvent.click(screen.getByRole("button", { name: "Development work runs on" }));
			expect(screen.getByRole("menuitem", { name: "build-box" })).toHaveAttribute("aria-disabled", "true");
		});
	});

	describe("composer Runs on", () => {
		it("starts on where placement would run the task", async () => {
			daemon({ hosts: [host()], resolve: { runsOn: "build-box", workerHost: "build-box", reason: "project" } });
			renderWith(<RunsOnPicker projectId="ao" onPick={() => undefined} />);
			expect(await screen.findByTestId("runs-on-trigger")).toHaveTextContent("build-box");
		});

		it("shows the person's pick for this one task, and picks it from the menu", async () => {
			daemon({ hosts: [host(), host({ name: "old-box", state: "needs_update" })], resolve: { runsOn: "build-box", workerHost: "build-box", reason: "project" } });
			const onPick = vi.fn();
			const view = renderWith(<RunsOnPicker projectId="ao" onPick={onPick} />);
			await userEvent.click(await screen.findByRole("button", { name: "Runs on: build-box" }));
			// A server that takes no work cannot be picked for a task, and says why.
			expect(screen.getByRole("menuitem", { name: "old-box · Needs update" })).toHaveAttribute("aria-disabled", "true");
			await userEvent.click(screen.getByRole("menuitem", { name: "This Mac" }));
			expect(onPick).toHaveBeenCalledWith("local");
			view.rerender(
				<QueryClientProvider client={new QueryClient()}>
					<TooltipProvider><RunsOnPicker projectId="ao" pick="local" onPick={onPick} /></TooltipProvider>
				</QueryClientProvider>,
			);
			expect(await screen.findByTestId("runs-on-trigger")).toHaveTextContent("This Mac");
		});

		it("stays on this Mac for a task that cannot leave it, and drops a server picked earlier", async () => {
			const { resolveQueries } = daemon({
				hosts: [host()],
				resolve: (query) => query.attachments ? { runsOn: "local", reason: "attachments" } : { runsOn: "build-box", workerHost: "build-box", reason: "global" },
			});
			const onPick = vi.fn();
			renderWith(<RunsOnPicker projectId="ao" pick="build-box" attachments onPick={onPick} />);
			expect(await screen.findByTestId("runs-on-trigger")).toHaveTextContent("This Mac");
			expect(resolveQueries).toContainEqual({ projectId: "ao", attachments: true });
			await waitFor(() => expect(onPick).toHaveBeenCalledWith(undefined));
			await userEvent.click(screen.getByRole("button", { name: "Runs on: This Mac" }));
			expect(screen.getByText("Servers can't take tasks with attached files")).toBeInTheDocument();
			expect(screen.getByRole("menuitem", { name: "build-box" })).toHaveAttribute("aria-disabled", "true");
		});
	});

	describe("pool of servers", () => {
		it("starts a pool with every server, then toggles servers in and out, keeping the last", async () => {
			const hosts = [host(), host({ name: "big-box" })];
			const { put } = daemon({ hosts });
			renderWith(<GlobalWorkerPlacementSection hosts={hosts} />);
			await userEvent.click(await screen.findByRole("button", { name: "Development work runs on" }));
			await userEvent.click(screen.getByRole("menuitem", { name: "Pool of servers" }));
			await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/worker-placement/default", { body: { runsOn: "pool", pool: ["big-box", "build-box"] } }));
			expect(await screen.findByText("Each new worker goes to the server with the most free slots; equally loaded servers take turns.")).toBeInTheDocument();
			await userEvent.click(await screen.findByRole("switch", { name: "Use build-box in the pool" }));
			await waitFor(() => expect(put).toHaveBeenLastCalledWith("/api/v1/worker-placement/default", { body: { runsOn: "pool", pool: ["big-box"] } }));
			await waitFor(() => expect(screen.getByRole("switch", { name: "Use big-box in the pool" })).toBeDisabled());
			expect(screen.getByRole("switch", { name: "Use build-box in the pool" })).not.toBeChecked();
		});

		it("offers no pool with a single server", async () => {
			const hosts = [host()];
			daemon({ hosts });
			renderWith(<GlobalWorkerPlacementSection hosts={hosts} />);
			await userEvent.click(await screen.findByRole("button", { name: "Development work runs on" }));
			expect(screen.queryByRole("menuitem", { name: "Pool of servers" })).toBeNull();
		});

		it("says when no server in the pool takes work", async () => {
			const hosts = [host({ state: "unreachable" }), host({ name: "big-box", state: "needs_update" })];
			daemon({ hosts, settings: { default: "pool", defaultPool: ["big-box", "build-box"], projects: [] } });
			renderWith(<GlobalWorkerPlacementSection hosts={hosts} />);
			expect(await screen.findByText("No server in the pool takes new work right now.")).toBeInTheDocument();
		});

		it("a project shows the global pool it follows, and can have a pool of its own", async () => {
			const hosts = [host(), host({ name: "big-box" })];
			const { put } = daemon({ hosts, settings: { default: "pool", defaultPool: ["big-box", "build-box"], projects: [] }, resolve: { runsOn: "pool", reason: "global" } });
			renderWith(<ProjectWorkerPlacementSettings projectId="ao" />);
			const trigger = await screen.findByRole("button", { name: "Development work runs on" });
			await waitFor(() => expect(trigger).toHaveTextContent("Global default (Pool: big-box, build-box)"));
			await userEvent.click(trigger);
			await userEvent.click(screen.getByRole("menuitem", { name: "Pool of servers" }));
			await waitFor(() => expect(put).toHaveBeenCalledWith("/api/v1/worker-placement/projects/{projectId}", { params: { path: { projectId: "ao" } }, body: { runsOn: "pool", pool: ["big-box", "build-box"] } }));
		});

		it("the composer shows a pool placement and can pick the pool for one task", async () => {
			daemon({ hosts: [host(), host({ name: "big-box" })], resolve: { runsOn: "build-box", workerHost: "build-box", reason: "project" } });
			const onPick = vi.fn();
			const view = renderWith(<RunsOnPicker projectId="ao" onPick={onPick} />);
			await userEvent.click(await screen.findByRole("button", { name: "Runs on: build-box" }));
			await userEvent.click(screen.getByRole("menuitem", { name: "Pool of servers" }));
			expect(onPick).toHaveBeenCalledWith("pool");
			view.rerender(
				<QueryClientProvider client={new QueryClient()}>
					<TooltipProvider><RunsOnPicker projectId="ao" pick="pool" onPick={onPick} /></TooltipProvider>
				</QueryClientProvider>,
			);
			expect(await screen.findByTestId("runs-on-trigger")).toHaveTextContent("Pool of servers");
		});
	});
});
