import { describe, expect, it } from "vitest";
import { sessionAgentExited, type WorkspaceSession } from "../types/workspace";
import { canParkSession, canWakeSession, formatWakeTime, parkedStatusDetail, parkingErrorMessage } from "./session-parking";
import { toParkedField } from "../hooks/useWorkspaceQuery";

const worker: WorkspaceSession = {
	id: "sess-1",
	workspaceId: "proj-1",
	workspaceName: "my-app",
	title: "Fix the thing",
	provider: "claude-code",
	kind: "worker",
	status: "idle",
	activity: { state: "idle", lastActivityAt: "2026-12-11T09:00:00Z" },
	updatedAt: "2026-12-11T09:00:00Z",
	prs: [],
};

const parkedWorker: WorkspaceSession = {
	...worker,
	status: "parked",
	displayStatus: "Parked",
	activity: { state: "exited", lastActivityAt: "2026-12-11T10:00:00Z" },
	parked: { parkedAt: "2026-12-11T10:00:00Z", reason: "manual" },
};

describe("parkedStatusDetail", () => {
	const now = new Date(2026, 11, 11, 9, 0);

	it("says a worker was parked by hand", () => {
		expect(parkedStatusDetail(parkedWorker, undefined, now)).toBe("By hand");
	});

	it("shows the note in place of the reason", () => {
		expect(parkedStatusDetail({ ...parkedWorker, parked: { ...parkedWorker.parked!, note: "waiting on PR #110" } }, undefined, now)).toBe("waiting on PR #110");
	});

	it("adds the wake time when there is one", () => {
		const wakeAt = new Date(2026, 11, 11, 14, 30).toISOString();
		const detail = parkedStatusDetail({ ...parkedWorker, parked: { ...parkedWorker.parked!, wakeAt } }, undefined, now);
		expect(detail).toBe(`By hand · wakes ${formatWakeTime(wakeAt, now)}`);
		expect(detail).toMatch(/30/);
	});

	it("dates a wake time on another day", () => {
		const wakeAt = new Date(2026, 11, 12, 8, 0).toISOString();
		expect(formatWakeTime(wakeAt, now, "en-US")).toMatch(/Dec 12/);
		expect(formatWakeTime(new Date(2026, 11, 11, 14, 30).toISOString(), now, "en-US")).not.toMatch(/Dec/);
	});

	it("explains a failed wake in the daemon's words", () => {
		const failed = { ...parkedWorker, displayStatus: "Wake failed", parked: { ...parkedWorker.parked!, wakeFailedAt: "2026-12-11T10:05:00Z", wakeError: "claude: no conversation found" } };
		expect(parkedStatusDetail(failed, undefined, now)).toBe("claude: no conversation found");
	});

	it("is absent for a worker that is not parked, or was archived", () => {
		expect(parkedStatusDetail(worker)).toBeUndefined();
		expect(parkedStatusDetail({ ...parkedWorker, isTerminated: true })).toBeUndefined();
	});
});

describe("park and wake availability", () => {
	it("offers Park for a running local worker, busy or not", () => {
		expect(canParkSession(worker)).toBe(true);
		expect(canParkSession({ ...worker, activity: { state: "active", lastActivityAt: "" } })).toBe(true);
	});

	it.each([
		["an orchestrator", { kind: "orchestrator" as const }],
		["a parked worker", { parked: parkedWorker.parked }],
		["an exited agent", { activity: { state: "exited" as const, lastActivityAt: "" } }],
		["an archived session", { isTerminated: true }],
		["a Cloud session", { cloud: { orgId: "org-1" } as WorkspaceSession["cloud"] }],
	])("does not offer Park for %s", (_name, fields) => {
		expect(canParkSession({ ...worker, ...fields })).toBe(false);
	});

	it("offers Wake only for a parked worker", () => {
		expect(canWakeSession(parkedWorker)).toBe(true);
		expect(canWakeSession(worker)).toBe(false);
	});

	it("offers Park and Wake for workers placed on a server", () => {
		const workerHost = { name: "vm", state: "connected" as const };
		expect(canParkSession({ ...worker, workerHost })).toBe(true);
		expect(canWakeSession({ ...parkedWorker, workerHost })).toBe(true);
	});

	it("never treats a parked worker as an exited one to resume", () => {
		expect(sessionAgentExited(parkedWorker)).toBe(false);
		expect(sessionAgentExited({ ...parkedWorker, parked: undefined })).toBe(true);
	});
});

describe("parkingErrorMessage", () => {
	it.each([
		["working", "taking a turn"],
		["command", "running a command"],
		["approval", "approval or input"],
		["starting", "still starting"],
		["resume", "resumed exactly"],
	])("explains a park refused because of %s", (reason, fragment) => {
		expect(parkingErrorMessage({ code: "SESSION_NOT_PARKABLE", message: "refused", details: { reason } })).toContain(fragment);
	});

	it("keeps an unknown refusal's own message", () => {
		expect(parkingErrorMessage({ code: "SOMETHING_ELSE", message: "Another operation owns the session" })).toBe("Another operation owns the session");
	});
});

describe("toParkedField", () => {
	it("carries the parked fact, including a wake time from a newer daemon", () => {
		expect(toParkedField({ parkedAt: "2026-12-11T10:00:00Z", reason: "manual", note: "", wakeAt: "2026-12-11T14:30:00Z", wakeFailedAt: null })).toEqual({
			parked: { parkedAt: "2026-12-11T10:00:00Z", reason: "manual", wakeAt: "2026-12-11T14:30:00Z" },
		});
		expect(toParkedField(undefined)).toEqual({});
	});
});
