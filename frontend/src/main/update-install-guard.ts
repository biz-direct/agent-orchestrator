import { execFile } from "node:child_process";
import { closeSync, openSync, readFileSync, readSync, readdirSync, renameSync, rmSync, statSync, writeFileSync } from "node:fs";
import path from "node:path";

export const INSTALL_LOCK_FILE = "update-install.lock";
export const INSTALL_LOCK_LIFETIME_MS = 30 * 60_000;
export const SHIPIT_LOG_MIRROR = "shipit-last.log";
const SHIPIT_LOG_TAIL_BYTES = 16 * 1024;

export type InstallLock = {
	version: string;
	fromVersion: string;
	pid: number;
	startedAt: number;
};

export type PendingInstallAssessment =
	| { kind: "idle" }
	| { kind: "in-progress"; version?: string }
	| { kind: "succeeded"; version: string }
	| { kind: "failed"; version?: string; orphaned: boolean };

function lockPath(stateDir: string): string {
	return path.join(stateDir, INSTALL_LOCK_FILE);
}

function validLock(value: unknown): value is InstallLock {
	if (typeof value !== "object" || value === null) return false;
	const lock = value as Partial<InstallLock>;
	return typeof lock.version === "string" && lock.version.length > 0 &&
		typeof lock.fromVersion === "string" &&
		typeof lock.pid === "number" && Number.isInteger(lock.pid) && lock.pid > 0 &&
		typeof lock.startedAt === "number" && Number.isFinite(lock.startedAt);
}

export function readInstallLock(stateDir: string): InstallLock | undefined {
	try {
		const parsed: unknown = JSON.parse(readFileSync(lockPath(stateDir), "utf8"));
		return validLock(parsed) ? parsed : undefined;
	} catch {
		return undefined;
	}
}

function lockIsLive(lock: InstallLock, now: number, processAlive: (pid: number) => boolean): boolean {
	const age = now - lock.startedAt;
	return age >= 0 && age <= INSTALL_LOCK_LIFETIME_MS && processAlive(lock.pid);
}

export function acquireInstallLock(
	stateDir: string,
	lock: InstallLock,
	options: { now?: number; processAlive: (pid: number) => boolean },
): { acquired: true } | { acquired: false; holder: InstallLock } {
	const file = lockPath(stateDir);
	const payload = `${JSON.stringify(lock)}\n`;
	try {
		const fd = openSync(file, "wx", 0o600);
		try { writeFileSync(fd, payload); } finally { closeSync(fd); }
		return { acquired: true };
	} catch (error) {
		if ((error as NodeJS.ErrnoException).code !== "EEXIST") throw error;
	}
	const holder = readInstallLock(stateDir);
	if (holder && holder.pid !== lock.pid && lockIsLive(holder, options.now ?? Date.now(), options.processAlive)) {
		return { acquired: false, holder };
	}
	const temporary = `${file}.${process.pid}.tmp`;
	writeFileSync(temporary, payload, { mode: 0o600 });
	renameSync(temporary, file);
	return { acquired: true };
}

export function releaseInstallLock(stateDir: string, pid?: number): void {
	if (pid !== undefined) {
		const holder = readInstallLock(stateDir);
		if (holder && holder.pid !== pid) return;
	}
	rmSync(lockPath(stateDir), { force: true });
}

export function assessPendingInstall(input: {
	lock: InstallLock | undefined;
	runningVersion: string;
	shipItRunning: boolean;
	shipItRequestPresent: boolean;
}): PendingInstallAssessment {
	const { lock, runningVersion, shipItRunning, shipItRequestPresent } = input;
	if (lock && lock.version === runningVersion) return { kind: "succeeded", version: lock.version };
	if (shipItRunning) return { kind: "in-progress", ...(lock ? { version: lock.version } : {}) };
	if (lock) return { kind: "failed", version: lock.version, orphaned: false };
	if (shipItRequestPresent) return { kind: "failed", orphaned: true };
	return { kind: "idle" };
}

export function shipItJobLabel(bundleId: string): string {
	return `${bundleId}.ShipIt`;
}

export function parseLaunchctlPid(output: string): number | undefined {
	const match = /"PID"\s*=\s*(\d+)\s*;/.exec(output);
	const pid = match ? Number(match[1]) : NaN;
	return Number.isInteger(pid) && pid > 0 ? pid : undefined;
}

export function probeShipItRunning(bundleId: string): Promise<boolean> {
	return new Promise((resolve) => {
		execFile("/bin/launchctl", ["list", shipItJobLabel(bundleId)], { timeout: 3000 }, (error, stdout) => {
			resolve(!error && parseLaunchctlPid(String(stdout)) !== undefined);
		});
	});
}

export function parseRunningAppInstances(psOutput: string, appPath: string, selfPid: number): number[] {
	const prefix = `${path.resolve(appPath)}/Contents/MacOS/`;
	const pids: number[] = [];
	for (const line of psOutput.split("\n")) {
		const match = /^\s*(\d+)\s+(.+)$/.exec(line);
		if (!match) continue;
		const pid = Number(match[1]);
		if (pid !== selfPid && match[2].startsWith(prefix)) pids.push(pid);
	}
	return pids;
}

export function otherAppInstances(appPath: string, selfPid = process.pid): Promise<number[]> {
	return new Promise((resolve) => {
		execFile("/bin/ps", ["-axo", "pid=,command="], { timeout: 3000, maxBuffer: 8 * 1024 * 1024 }, (error, stdout) => {
			resolve(error ? [] : parseRunningAppInstances(String(stdout), appPath, selfPid));
		});
	});
}

export function readLogTail(file: string, maxBytes = SHIPIT_LOG_TAIL_BYTES): string | undefined {
	let fd: number | undefined;
	try {
		const size = statSync(file).size;
		const length = Math.min(size, maxBytes);
		const buffer = Buffer.alloc(length);
		fd = openSync(file, "r");
		readSync(fd, buffer, 0, length, size - length);
		return buffer.toString("utf8");
	} catch {
		return undefined;
	} finally {
		if (fd !== undefined) closeSync(fd);
	}
}

export function clearShipItStaging(shipItDir: string): string[] {
	if (!path.basename(shipItDir).endsWith(".ShipIt")) return [];
	let names: string[];
	try {
		names = readdirSync(shipItDir);
	} catch {
		return [];
	}
	const removed: string[] = [];
	for (const name of names) {
		if (name !== "ShipItState.plist" && !name.startsWith("update.")) continue;
		rmSync(path.join(shipItDir, name), { recursive: true, force: true });
		removed.push(name);
	}
	return removed;
}
