import { execFile } from "node:child_process";
import { isTransientMacAppPath } from "../shared/cli-link";
import type { DaemonLaunchSpec } from "../shared/daemon-launch";
import type { StartAtLoginView } from "../shared/start-at-login";

export type ServiceCommandResult = { code: number; stdout: string; stderr: string };

export type StartAtLoginDeps = {
	platform: NodeJS.Platform;
	appImage: string | undefined;
	launch: () => DaemonLaunchSpec | null;
	env: () => NodeJS.ProcessEnv;
	run: (command: string, args: string[], env: NodeJS.ProcessEnv) => Promise<ServiceCommandResult>;
};

type ServiceStatus = { installed?: boolean; enabled?: boolean; conflictingUnit?: string; otherProgram?: boolean };

const LAUNCH_ONLY_ENV = ["AO_OWNER", "AO_APP_RUN_ID", "AO_BROWSER_RUNTIME_TOKEN", "AO_BROWSER_RUNTIME_TOKEN_STDIN", "AO_APPIMAGE"];
const SERVICE_COMMAND_TIMEOUT_MS = 180_000;
const DETAIL_LIMIT = 600;

function serviceBinary(deps: StartAtLoginDeps): string | null {
	if (deps.platform !== "darwin" && deps.platform !== "linux") return null;
	// An AppImage runs from a mount that is gone after it quits, so a service cannot start it.
	if (deps.appImage) return null;
	const launch = deps.launch();
	return launch && launch.source !== "configured" ? launch.command : null;
}

function serviceEnv(deps: StartAtLoginDeps): NodeJS.ProcessEnv {
	const env = { ...deps.env() };
	for (const key of LAUNCH_ONLY_ENV) delete env[key];
	return env;
}

function commandDetail(result: ServiceCommandResult): string {
	let text = result.stderr.trim() || result.stdout.trim();
	try {
		const message = (JSON.parse(text) as { error?: { message?: unknown } }).error?.message;
		if (typeof message === "string") text = message;
	} catch {
		text = text.replace(/^Error:\s*/i, "");
	}
	return text.length > DETAIL_LIMIT ? `${text.slice(0, DETAIL_LIMIT)}…` : text;
}

function viewOf(status: ServiceStatus): StartAtLoginView {
	if (!status.installed) return { state: "notInstalled" };
	if (status.conflictingUnit) return { state: "failed", installed: true, problem: "conflict", detail: status.conflictingUnit };
	if (status.otherProgram) return { state: "failed", installed: true, problem: "otherCopy" };
	if (status.enabled === false) return { state: "failed", installed: true, problem: "notEnabled" };
	return { state: "installed" };
}

async function readStatus(deps: StartAtLoginDeps, binary: string): Promise<{ status: ServiceStatus } | { error: string }> {
	const result = await deps.run(binary, ["service", "status", "--json"], serviceEnv(deps));
	if (result.code !== 0) return { error: commandDetail(result) };
	try {
		return { status: JSON.parse(result.stdout) as ServiceStatus };
	} catch {
		return { error: result.stdout.trim().slice(0, DETAIL_LIMIT) };
	}
}

export async function readStartAtLogin(deps: StartAtLoginDeps): Promise<StartAtLoginView> {
	const binary = serviceBinary(deps);
	if (!binary) return { state: "unsupported" };
	const read = await readStatus(deps, binary);
	if ("error" in read) return { state: "failed", installed: false, problem: "command", detail: read.error };
	if (!read.status.installed && isTransientMacAppPath(deps.platform, binary)) return { state: "failed", installed: false, problem: "moveApp" };
	return viewOf(read.status);
}

/** Installs or removes the service, then reports what `ao service status` finds, never the request. */
export async function setStartAtLogin(deps: StartAtLoginDeps, on: boolean): Promise<StartAtLoginView> {
	const binary = serviceBinary(deps);
	if (!binary) return { state: "unsupported" };
	if (on && isTransientMacAppPath(deps.platform, binary)) {
		const read = await readStatus(deps, binary);
		return { state: "failed", installed: !("error" in read) && read.status.installed === true, problem: "moveApp" };
	}
	const changed = await deps.run(binary, ["service", on ? "install" : "uninstall", "--json"], serviceEnv(deps));
	const read = await readStatus(deps, binary);
	if ("error" in read) {
		return { state: "failed", installed: false, problem: "command", detail: changed.code !== 0 ? commandDetail(changed) : read.error };
	}
	const view = viewOf(read.status);
	if (changed.code !== 0) return { state: "failed", installed: read.status.installed === true, problem: "command", detail: commandDetail(changed) };
	if (view.state === "failed") return view;
	if ((view.state === "installed") !== on) return { state: "failed", installed: view.state === "installed", problem: "notVerified" };
	return view;
}

export function runServiceCommand(command: string, args: string[], env: NodeJS.ProcessEnv): Promise<ServiceCommandResult> {
	return new Promise((resolve) => {
		execFile(command, args, { env, timeout: SERVICE_COMMAND_TIMEOUT_MS, maxBuffer: 1024 * 1024 }, (error, stdout, stderr) => {
			const code = error ? (typeof error.code === "number" ? error.code : 1) : 0;
			resolve({ code, stdout: String(stdout), stderr: String(stderr) || (error && !stdout ? error.message : "") });
		});
	});
}

export function registerStartAtLoginIpc(ipc: { handle: (channel: string, listener: (event: unknown, ...args: unknown[]) => unknown) => void }, deps: StartAtLoginDeps): void {
	let queue: Promise<unknown> = Promise.resolve();
	const serial = <T>(task: () => Promise<T>): Promise<T> => {
		const next = queue.then(task, task);
		queue = next.catch(() => undefined);
		return next;
	};
	ipc.handle("startAtLogin:get", () => serial(() => readStartAtLogin(deps)));
	ipc.handle("startAtLogin:set", (_event, on) => serial(() => setStartAtLogin(deps, on === true)));
}
