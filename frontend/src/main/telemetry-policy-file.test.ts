// @vitest-environment node
import { chmod, lstat, mkdtemp, readFile, symlink, writeFile } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { afterEach, describe, expect, it } from "vitest";
import { TelemetryPolicyAuthority, nodeTelemetryPolicyFileSystem, readTelemetryOptInSync, resolveDesktopDataDir } from "./telemetry-policy-file";
import { isolateDesktopWorkerEnvironment } from "./desktop-paths";

const dirs: string[] = [];
const makeDir = async () => {
	const dir = await mkdtemp(path.join(os.tmpdir(), "ao-policy-"));
	dirs.push(dir);
	return dir;
};

afterEach(async () => {
	const { rm } = await import("node:fs/promises");
	await Promise.all(dirs.splice(0).map((dir) => rm(dir, { recursive: true, force: true })));
});

describe("TelemetryPolicyAuthority", () => {
	it("materializes the off default as an owner-only durable record, even for packaged builds", async () => {
		const dataDir = await makeDir();
		const authority = new TelemetryPolicyAuthority({ dataDir, packagedDefault: true, platform: "linux" });
		const snapshot = await authority.load();
		const policyPath = path.join(dataDir, "telemetry_policy.json");
		const mode = (await lstat(policyPath)).mode & 0o777;
		expect(snapshot.eventsEnabled).toBe(false);
		expect(snapshot.acknowledged).toBe(true);
		expect(mode).toBe(0o600);
		expect(JSON.parse(await readFile(policyPath, "utf8"))).toEqual({
			schema_version: 3,
			events_enabled: false,
			consent_generation: snapshot.consentGeneration,
			updated_at: snapshot.updatedAt,
		});
	});

	it("treats a legacy version 2 record as off (it may only reflect the old default) and leaves the file alone", async () => {
		const dataDir = await makeDir();
		const policyPath = path.join(dataDir, "telemetry_policy.json");
		const raw = JSON.stringify({
			schema_version: 2,
			events_enabled: true,
			consent_generation: "7f80c8a9-ec67-4a16-a067-a444ffcc5cca",
			consent_production_enabled: false,
			updated_at: "2026-08-28T10:15:30.000Z",
		});
		await writeFile(policyPath, raw, { mode: 0o600 });
		const snapshot = await new TelemetryPolicyAuthority({ dataDir, platform: "linux" }).load();
		expect(snapshot).toMatchObject({ eventsEnabled: false, acknowledged: true });
		expect(readTelemetryOptInSync(dataDir)).toBe(false);
		expect(await readFile(policyPath, "utf8")).toBe(raw);
	});

	it("readTelemetryOptInSync is true only for an explicit v3 opt-in", async () => {
		const dataDir = await makeDir();
		expect(readTelemetryOptInSync(dataDir)).toBe(false);
		const authority = new TelemetryPolicyAuthority({ dataDir, platform: "linux" });
		await authority.load();
		expect(readTelemetryOptInSync(dataDir)).toBe(false);
		await authority.setEventsEnabled(true);
		expect(readTelemetryOptInSync(dataDir)).toBe(true);
		await authority.setEventsEnabled(false);
		expect(readTelemetryOptInSync(dataDir)).toBe(false);
	});

	it("does not resume a version 1 opt-in once the release gate opens, and leaves the file alone", async () => {
		const dataDir = await makeDir();
		const policyPath = path.join(dataDir, "telemetry_policy.json");
		const raw = JSON.stringify({
			schema_version: 1,
			events_enabled: true,
			consent_generation: "7f80c8a9-ec67-4a16-a067-a444ffcc5cca",
			updated_at: "2026-08-28T10:15:30.000Z",
		});
		await writeFile(policyPath, raw, { mode: 0o600 });

		const closed = await new TelemetryPolicyAuthority({ dataDir, packagedDefault: true, platform: "linux" }).load();
		expect(closed).toMatchObject({ eventsEnabled: false, acknowledged: true });

		const opened = await new TelemetryPolicyAuthority({ dataDir, packagedDefault: true, platform: "linux" }).load();
		expect(opened).toMatchObject({ eventsEnabled: false, acknowledged: true, consentGeneration: "7f80c8a9-ec67-4a16-a067-a444ffcc5cca" });
		expect(await readFile(policyPath, "utf8")).toBe(raw);
	});

	it("keeps a legacy version 2 opt-out despite its obsolete production flag", async () => {
		const dataDir = await makeDir();
		await writeFile(path.join(dataDir, "telemetry_policy.json"), JSON.stringify({
			schema_version: 2,
			events_enabled: false,
			consent_generation: "7f80c8a9-ec67-4a16-a067-a444ffcc5cca",
			consent_production_enabled: true,
			updated_at: "2026-08-28T10:15:30.000Z",
		}), { mode: 0o600 });
		const snapshot = await new TelemetryPolicyAuthority({ dataDir, packagedDefault: true, platform: "linux" }).load();
		expect(snapshot).toMatchObject({ eventsEnabled: false, acknowledged: true });
	});

	it.each(["symlink", "group-readable", "malformed"])("fails closed without replacing an unsafe %s authority", async (kind) => {
		const dataDir = await makeDir();
		const policyPath = path.join(dataDir, "telemetry_policy.json");
		if (kind === "symlink") {
			const target = path.join(dataDir, "target.json");
			await writeFile(target, "{}", { mode: 0o600 });
			await symlink(target, policyPath);
		} else {
			await writeFile(policyPath, kind === "malformed" ? "not-json" : JSON.stringify({
				schema_version: 1,
				events_enabled: true,
				consent_generation: "7f80c8a9-ec67-4a16-a067-a444ffcc5cca",
				updated_at: "2026-08-28T10:15:30.000Z",
			}), { mode: 0o600 });
			if (kind === "group-readable") await chmod(policyPath, 0o640);
		}
		const before = await readFile(policyPath, "utf8");
		const authority = new TelemetryPolicyAuthority({ dataDir, packagedDefault: true, platform: "linux" });
		const snapshot = await authority.load();
		expect(snapshot.eventsEnabled).toBe(false);
		expect(snapshot.acknowledged).toBe(false);
		expect(await readFile(policyPath, "utf8")).toBe(before);
	});

	it("does not acknowledge a replace until the containing directory is synced", async () => {
		const dataDir = await makeDir();
		const base = nodeTelemetryPolicyFileSystem;
		const authority = new TelemetryPolicyAuthority({
			dataDir,
			packagedDefault: false,
			platform: "linux",
			fs: { ...base, syncDirectory: async () => { throw new Error("directory fsync failed"); } },
		});
		await expect(authority.load()).rejects.toThrow("directory fsync failed");
		expect(authority.snapshot().eventsEnabled).toBe(false);
		expect(authority.snapshot().acknowledged).toBe(false);
	});

	it("retries an unacknowledged replacement without changing its generation", async () => {
		const dataDir = await makeDir();
		const base = nodeTelemetryPolicyFileSystem;
		let syncAttempts = 0;
		const authority = new TelemetryPolicyAuthority({
			dataDir,
			packagedDefault: false,
			platform: "linux",
			fs: {
				...base,
				syncDirectory: async (target) => {
					syncAttempts++;
					if (syncAttempts === 1) throw new Error("directory fsync failed");
					await base.syncDirectory(target);
				},
			},
		});
		await expect(authority.load()).rejects.toThrow("directory fsync failed");
		const pending = authority.snapshot();
		expect(pending.acknowledged).toBe(false);

		const retried = await authority.retryPendingReplacement();

		expect(retried).toMatchObject({
			eventsEnabled: pending.eventsEnabled,
			consentGeneration: pending.consentGeneration,
			updatedAt: pending.updatedAt,
			acknowledged: true,
		});
		expect(syncAttempts).toBe(2);
	});

	it("supports Windows defaults and durable opt-out replacements", async () => {
		const dataDir = await makeDir();
		const authority = new TelemetryPolicyAuthority({ dataDir, packagedDefault: true, platform: "win32" });
		expect(authority.durabilitySupported).toBe(true);
		expect(await authority.load()).toMatchObject({ eventsEnabled: false });
		expect(await authority.setEventsEnabled(true)).toMatchObject({ eventsEnabled: true, acknowledged: true });
		expect(await authority.setEventsEnabled(false)).toMatchObject({ eventsEnabled: false, acknowledged: true });
		expect(await new TelemetryPolicyAuthority({ dataDir, packagedDefault: true, platform: "win32" }).load()).toMatchObject({ eventsEnabled: false, acknowledged: true });
	});

	it.each(["EPERM", "EBUSY"])("retries a Windows %s replacement without changing the policy generation", async (code) => {
		const dataDir = await makeDir();
		const base = nodeTelemetryPolicyFileSystem;
		let attempts = 0;
		const authority = new TelemetryPolicyAuthority({
			dataDir, packagedDefault: true, platform: "win32",
			fs: { ...base, rename: async (from, to) => {
				attempts++;
				if (attempts === 2) throw Object.assign(new Error("locked"), { code });
				await base.rename(from, to);
			} },
		});
		await authority.load();
		const disabled = await authority.setEventsEnabled(false);
		expect(disabled).toMatchObject({ eventsEnabled: false, acknowledged: true });
		expect(attempts).toBe(3);
		expect((await new TelemetryPolicyAuthority({ dataDir, packagedDefault: true, platform: "win32" }).load()).consentGeneration).toBe(disabled.consentGeneration);
	});

});

it("resolves one absolute data directory against the daemon launch cwd", () => {
	expect(resolveDesktopDataDir({ AO_DATA_DIR: "relative-data" }, "/home/ao", "/work/checkout", false)).toBe("/work/checkout/relative-data");
	expect(resolveDesktopDataDir({}, "/home/ao", "/work/checkout", true)).toBe("/home/ao/.ao/data");
	expect(resolveDesktopDataDir({}, "/home/ao", "/work/checkout", false)).toBe("/home/ao/.ao-dev/data");
});

it("discards inherited worker daemon paths and port only for unpackaged worker launches", () => {
	const overrides = { AO_DATA_DIR: "/host/data", AO_RUN_FILE: "/host/running.json", AO_PORT: "3000" };
	const worker = { ...overrides, AO_SESSION_ID: "worker-1" };
	const packagedWorker = { ...worker };
	const standalone = { ...overrides };

	isolateDesktopWorkerEnvironment(worker, false);
	isolateDesktopWorkerEnvironment(packagedWorker, true);
	isolateDesktopWorkerEnvironment(standalone, false);

	expect(worker).toEqual({ AO_SESSION_ID: "worker-1" });
	expect(packagedWorker).toEqual({ ...overrides, AO_SESSION_ID: "worker-1" });
	expect(standalone).toEqual(overrides);
});
