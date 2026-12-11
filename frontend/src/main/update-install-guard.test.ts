// @vitest-environment node
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { existsSync, mkdirSync, mkdtempSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import {
	INSTALL_LOCK_FILE,
	INSTALL_LOCK_LIFETIME_MS,
	acquireInstallLock,
	assessPendingInstall,
	clearShipItStaging,
	parseLaunchctlPid,
	parseRunningAppInstances,
	readInstallLock,
	readLogTail,
	releaseInstallLock,
	type InstallLock,
} from "./update-install-guard";

let dir: string;
beforeEach(() => { dir = mkdtempSync(path.join(os.tmpdir(), "ao-install-guard-")); });
afterEach(() => { rmSync(dir, { recursive: true, force: true }); });

const lock = (overrides: Partial<InstallLock> = {}): InstallLock => ({
	version: "0.3.2", fromVersion: "0.2.8", pid: 1111, startedAt: 1_000_000, ...overrides,
});

describe("install lock", () => {
	it("refuses a second install while a live process holds a fresh lock", () => {
		const alive = () => true;
		expect(acquireInstallLock(dir, lock(), { now: 1_000_100, processAlive: alive })).toEqual({ acquired: true });
		const second = acquireInstallLock(dir, lock({ pid: 2222 }), { now: 1_000_200, processAlive: alive });
		expect(second).toEqual({ acquired: false, holder: lock() });
		expect(readInstallLock(dir)?.pid).toBe(1111);
	});

	it("takes over a lock whose holder exited or that outlived its lifetime", () => {
		acquireInstallLock(dir, lock(), { now: 1_000_100, processAlive: () => true });
		expect(acquireInstallLock(dir, lock({ pid: 2222 }), { now: 1_000_200, processAlive: () => false }).acquired).toBe(true);
		expect(readInstallLock(dir)?.pid).toBe(2222);
		const expired = 1_000_000 + INSTALL_LOCK_LIFETIME_MS + 1;
		expect(acquireInstallLock(dir, lock({ pid: 3333 }), { now: expired, processAlive: () => true }).acquired).toBe(true);
		expect(readInstallLock(dir)?.pid).toBe(3333);
	});

	it("lets the holder re-acquire and only releases its own lock when scoped", () => {
		acquireInstallLock(dir, lock(), { processAlive: () => true });
		expect(acquireInstallLock(dir, lock({ version: "0.3.3" }), { processAlive: () => true }).acquired).toBe(true);
		releaseInstallLock(dir, 9999);
		expect(readInstallLock(dir)?.version).toBe("0.3.3");
		releaseInstallLock(dir, 1111);
		expect(existsSync(path.join(dir, INSTALL_LOCK_FILE))).toBe(false);
	});

	it("treats a corrupt lock as absent", () => {
		writeFileSync(path.join(dir, INSTALL_LOCK_FILE), "{not json");
		expect(readInstallLock(dir)).toBeUndefined();
		expect(acquireInstallLock(dir, lock(), { processAlive: () => true }).acquired).toBe(true);
	});
});

describe("assessPendingInstall", () => {
	it.each([
		["installed version is running", { lock: lock(), runningVersion: "0.3.2", shipItRunning: true, shipItRequestPresent: true }, { kind: "succeeded", version: "0.3.2" }],
		["ShipIt still owns the staged update", { lock: lock(), runningVersion: "0.2.8", shipItRunning: true, shipItRequestPresent: true }, { kind: "in-progress", version: "0.3.2" }],
		["ShipIt from an older build is running", { lock: undefined, runningVersion: "0.2.8", shipItRunning: true, shipItRequestPresent: true }, { kind: "in-progress" }],
		["ShipIt gave up", { lock: lock(), runningVersion: "0.2.8", shipItRunning: false, shipItRequestPresent: true }, { kind: "failed", version: "0.3.2", orphaned: false }],
		["half-consumed request with no owner", { lock: undefined, runningVersion: "0.2.8", shipItRunning: false, shipItRequestPresent: true }, { kind: "failed", orphaned: true }],
		["nothing pending", { lock: undefined, runningVersion: "0.2.8", shipItRunning: false, shipItRequestPresent: false }, { kind: "idle" }],
	] as const)("%s", (_name, input, expected) => {
		expect(assessPendingInstall(input)).toEqual(expected);
	});
});

it("reads the ShipIt job PID only when launchctl reports one", () => {
	expect(parseLaunchctlPid('{\n\t"LimitLoadToSessionType" = "Aqua";\n\t"PID" = 4242;\n\t"Label" = "x.ShipIt";\n};')).toBe(4242);
	expect(parseLaunchctlPid('{\n\t"LastExitStatus" = 256;\n\t"Label" = "x.ShipIt";\n};')).toBeUndefined();
});

it("finds other main processes of the same bundle but not helpers or this process", () => {
	const app = "/Applications/Agent Orchestrator.app";
	const ps = [
		`  100 ${app}/Contents/MacOS/Agent Orchestrator`,
		`  200 ${app}/Contents/MacOS/Agent Orchestrator --hidden`,
		`  300 ${app}/Contents/Frameworks/Agent Orchestrator Helper.app/Contents/MacOS/Agent Orchestrator Helper --type=gpu`,
		`  400 /Applications/Other.app/Contents/MacOS/Other`,
	].join("\n");
	expect(parseRunningAppInstances(ps, app, 100)).toEqual([200]);
});

it("re-stages by removing only ShipIt's staged bundle and request, keeping its logs", () => {
	const shipIt = path.join(dir, "dev.agent-orchestrator.desktop.ShipIt");
	mkdirSync(path.join(shipIt, "update.abc", "Orchestrator.app", "Contents"), { recursive: true });
	writeFileSync(path.join(shipIt, "ShipItState.plist"), "request");
	writeFileSync(path.join(shipIt, "ShipIt_stderr.log"), "log");
	expect(clearShipItStaging(shipIt).sort()).toEqual(["ShipItState.plist", "update.abc"]);
	expect(readdirSync(shipIt)).toEqual(["ShipIt_stderr.log"]);
	const elsewhere = path.join(dir, "not-shipit");
	mkdirSync(path.join(elsewhere, "update.x"), { recursive: true });
	expect(clearShipItStaging(elsewhere)).toEqual([]);
	expect(existsSync(path.join(elsewhere, "update.x"))).toBe(true);
});

it("reads a bounded tail of a log and tolerates a missing file", () => {
	const file = path.join(dir, "ShipIt_stderr.log");
	writeFileSync(file, `${"old line\n".repeat(1000)}Failed to copy bundle accept.js\n`);
	const tail = readLogTail(file, 64);
	expect(tail?.length).toBe(64);
	expect(tail?.endsWith("Failed to copy bundle accept.js\n")).toBe(true);
	expect(readLogTail(path.join(dir, "missing.log"))).toBeUndefined();
});
