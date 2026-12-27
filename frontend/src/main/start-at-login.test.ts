// @vitest-environment node
import { describe, expect, it } from "vitest";
import { readStartAtLogin, setStartAtLogin, type ServiceCommandResult, type StartAtLoginDeps } from "./start-at-login";

const AO = "/Applications/Orchestrator.app/Contents/Resources/daemon/ao";

function fakeService(script: { install?: ServiceCommandResult; uninstall?: ServiceCommandResult; installs?: boolean; status?: () => ServiceCommandResult } = {}) {
	const calls: Array<{ command: string; args: string[]; env: NodeJS.ProcessEnv }> = [];
	let installed = false;
	const ok = (stdout = ""): ServiceCommandResult => ({ code: 0, stdout, stderr: "" });
	const deps: StartAtLoginDeps = {
		platform: "darwin",
		appImage: undefined,
		launch: () => ({ command: AO, args: ["daemon"], cwd: "/", shell: false, source: "bundled" }),
		env: () => ({ HOME: "/h", PATH: "/opt/homebrew/bin:/usr/bin", AO_OWNER: "app", AO_APP_RUN_ID: "run-1", AO_TMUX_BINARY: "/h/.ao/data/runtime/tmux/x/tmux", AO_TMUX_SOCKET_NAME: "ao" }),
		run: async (command, args, env) => {
			calls.push({ command, args, env });
			const action = args[1];
			if (action === "install") {
				if (script.installs !== false) installed = true;
				return script.install ?? ok();
			}
			if (action === "uninstall") {
				installed = false;
				return script.uninstall ?? ok();
			}
			return script.status?.() ?? ok(JSON.stringify({ manager: "launchd", name: "dev.agent-orchestrator.serve", installed, loaded: installed }));
		},
	};
	return { deps, calls };
}

describe("start at login", () => {
	it("is hidden where the service definition is not supported, and runs nothing there", async () => {
		for (const patch of [{ platform: "win32" as const }, { appImage: "/home/u/Orchestrator.AppImage" }, { launch: () => ({ command: "ao daemon", args: [], cwd: "/", shell: true, source: "configured" as const }) }]) {
			const { deps, calls } = fakeService();
			const patched = { ...deps, ...patch };
			expect(await readStartAtLogin(patched)).toEqual({ state: "unsupported" });
			expect(await setStartAtLogin(patched, true)).toEqual({ state: "unsupported" });
			expect(calls).toEqual([]);
		}
	});

	it("will not install from a disk image or a translocated app, whose path is gone after a restart, but still turns an earlier install off", async () => {
		for (const command of ["/private/var/folders/x/T/AppTranslocation/id/d/Orchestrator.app/Contents/Resources/daemon/ao", "/Volumes/Orchestrator/Orchestrator.app/Contents/Resources/daemon/ao"]) {
			const { deps, calls } = fakeService();
			const moved = { ...deps, launch: () => ({ command, args: ["daemon"], cwd: "/", shell: false, source: "bundled" as const }) };
			expect(await readStartAtLogin(moved)).toEqual({ state: "failed", installed: false, problem: "moveApp" });
			expect(await setStartAtLogin(moved, true)).toEqual({ state: "failed", installed: false, problem: "moveApp" });
			expect(calls.map((call) => call.args[1])).toEqual(["status", "status"]);
			expect(await setStartAtLogin(moved, false)).toEqual({ state: "notInstalled" });
			expect(calls.map((call) => call.args[1])).toContain("uninstall");
		}
	});

	it("installs with the daemon's tools but not its launch identity, and reports what status then finds", async () => {
		const { deps, calls } = fakeService();
		expect(await readStartAtLogin(deps)).toEqual({ state: "notInstalled" });
		expect(await setStartAtLogin(deps, true)).toEqual({ state: "installed" });
		const install = calls.find((call) => call.args[1] === "install");
		expect(install?.command).toBe(AO);
		expect(install?.args).toEqual(["service", "install", "--json"]);
		expect(install?.env).toMatchObject({ PATH: "/opt/homebrew/bin:/usr/bin", AO_TMUX_BINARY: "/h/.ao/data/runtime/tmux/x/tmux", AO_TMUX_SOCKET_NAME: "ao" });
		expect(install?.env.AO_OWNER).toBeUndefined();
		expect(install?.env.AO_APP_RUN_ID).toBeUndefined();
		expect(calls.at(-1)?.args).toEqual(["service", "status", "--json"]);

		expect(await setStartAtLogin(deps, false)).toEqual({ state: "notInstalled" });
	});

	it("reports a refused install with the command's reason and the state status finds", async () => {
		const { deps } = fakeService({ installs: false, install: { code: 1, stdout: "", stderr: '{"error":{"message":"a launchd job named dev.agent-orchestrator.serve is already loaded","exitCode":1}}\n' } });
		expect(await setStartAtLogin(deps, true)).toEqual({
			state: "failed",
			installed: false,
			problem: "command",
			detail: "a launchd job named dev.agent-orchestrator.serve is already loaded",
		});
	});

	it("keeps the switch on when the service was installed but its daemon was not verified", async () => {
		const { deps } = fakeService({ install: { code: 1, stdout: "", stderr: "Error: service installed, but the daemon is starting now" } });
		expect(await setStartAtLogin(deps, true)).toMatchObject({ state: "failed", installed: true, problem: "command" });
	});

	it("never reports success that status does not confirm", async () => {
		const { deps } = fakeService({ installs: false });
		expect(await setStartAtLogin(deps, true)).toEqual({ state: "failed", installed: false, problem: "notVerified" });
	});

	it("says when a systemd unit is installed but would not start at login, or is shadowed by another", async () => {
		const disabled = fakeService({ status: () => ({ code: 0, stderr: "", stdout: JSON.stringify({ installed: true, loaded: false, enabled: false }) }) });
		expect(await readStartAtLogin({ ...disabled.deps, platform: "linux" })).toEqual({ state: "failed", installed: true, problem: "notEnabled" });
		const shadowed = fakeService({ status: () => ({ code: 0, stderr: "", stdout: JSON.stringify({ installed: true, conflictingUnit: "/etc/systemd/user/agent-orchestrator-serve.service" }) }) });
		expect(await readStartAtLogin({ ...shadowed.deps, platform: "linux" })).toEqual({ state: "failed", installed: true, problem: "conflict", detail: "/etc/systemd/user/agent-orchestrator-serve.service" });
	});

	it("says when the service runs another copy of Orchestrator, and turning it on again points it at this one", async () => {
		let other = true;
		const { deps } = fakeService({ status: () => ({ code: 0, stdout: JSON.stringify({ installed: true, loaded: true, otherProgram: other }), stderr: "" }) });
		expect(await readStartAtLogin(deps)).toEqual({ state: "failed", installed: true, problem: "otherCopy" });
		other = false;
		expect(await setStartAtLogin(deps, true)).toEqual({ state: "installed" });
	});

	it("reports a status that cannot be read instead of guessing", async () => {
		const { deps } = fakeService({ status: () => ({ code: 1, stdout: "", stderr: "Error: launchctl print: exit status 5" }) });
		expect(await readStartAtLogin(deps)).toEqual({ state: "failed", installed: false, problem: "command", detail: "launchctl print: exit status 5" });
	});
});
