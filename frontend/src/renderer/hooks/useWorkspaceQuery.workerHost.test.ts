import { beforeEach, describe, expect, it, vi } from "vitest";

const { getMock } = vi.hoisted(() => ({ getMock: vi.fn() }));

vi.mock("../lib/api-client", async (importOriginal) => {
	const actual = await importOriginal<typeof import("../lib/api-client")>();
	return { ...actual, apiClient: { GET: getMock }, hasTrustedApiBaseUrl: () => true };
});
vi.mock("../lib/telemetry", () => ({ captureRendererEvent: vi.fn().mockResolvedValue(undefined) }));

import type { WorkspaceSummary } from "../types/workspace";
import { listedSession, workspaceQueryOptions } from "./useWorkspaceQuery";

// Shaped as the daemon lists them: a remote worker's projectId is the local
// project's id, and workerHost is the only sign it runs on a server.
const view = (over: Record<string, unknown>) => ({
	id: "s",
	projectId: "proj-1",
	kind: "worker",
	harness: "claude-code",
	status: "working",
	activity: { state: "active", lastActivityAt: "2026-12-01T10:00:00Z" },
	isTerminated: false,
	displayName: "s",
	createdAt: "2026-12-01T10:00:00Z",
	updatedAt: "2026-12-01T10:00:00Z",
	lastEventAt: "2026-12-01T10:00:00Z",
	mode: "chat",
	prs: [],
	...over,
});

describe("remote workers in the local workspace list", () => {
	beforeEach(() => {
		getMock.mockReset().mockImplementation(async (url: string) => {
			if (url === "/api/v1/projects") return { data: { projects: [{ id: "proj-1", name: "Project One", path: "/repo" }] } };
			if (url === "/api/v1/sessions") {
				return {
					data: {
						sessions: [
							view({ id: "proj-1-1", displayName: "Local worker" }),
							view({ id: "vm-proj-1-1", displayName: "Remote worker", branch: "ao/vm-proj-1-1", workerHost: { name: "ao-worker", state: "connected" } }),
							view({ id: "vm-proj-1-2", displayName: "Remote, server down", workerHost: { name: "ao-worker", state: "unreachable" } }),
							// A destroyed remote worker, should a daemon list one.
							view({ id: "vm-proj-1-3", displayName: "Destroyed remote", isTerminated: true, status: "terminated", workerHost: { name: "ao-worker", state: "connected" } }),
							// A local worker that ended stays listed, as before.
							view({ id: "proj-1-2", displayName: "Ended local", isTerminated: true, status: "terminated" }),
						],
					},
				};
			}
			throw new Error(`unexpected GET ${url}`);
		});
	});

	it("lists remote workers under their local project with their server", async () => {
		const workspaces = (await workspaceQueryOptions.queryFn()) as WorkspaceSummary[];
		const project = workspaces.find((workspace) => workspace.id === "proj-1")!;
		const byId = new Map(project.sessions.map((session) => [session.id, session]));

		expect(byId.get("vm-proj-1-1")).toMatchObject({
			workspaceId: "proj-1",
			branch: "ao/vm-proj-1-1",
			status: "working",
			workerHost: { name: "ao-worker", state: "connected" },
		});
		// Status keeps its last reported value; the server's state says it is stale.
		expect(byId.get("vm-proj-1-2")).toMatchObject({ status: "working", workerHost: { state: "unreachable" } });
		expect(byId.get("proj-1-1")).not.toHaveProperty("workerHost");
		// A remote worker never carries the remote-daemon hostId.
		expect(byId.get("vm-proj-1-1")).not.toHaveProperty("hostId");
	});

	it("never lists a destroyed remote worker, and keeps ended local ones", async () => {
		const workspaces = (await workspaceQueryOptions.queryFn()) as WorkspaceSummary[];
		const ids = workspaces.find((workspace) => workspace.id === "proj-1")!.sessions.map((session) => session.id);
		expect(ids).not.toContain("vm-proj-1-3");
		expect(ids).toContain("proj-1-2");
	});
});

describe("listedSession", () => {
	it("drops only terminated remote workers", () => {
		expect(listedSession({ isTerminated: true, workerHost: { name: "vm", state: "connected" } })).toBe(false);
		expect(listedSession({ isTerminated: false, workerHost: { name: "vm", state: "unreachable" } })).toBe(true);
		expect(listedSession({ isTerminated: true })).toBe(true);
	});
});
