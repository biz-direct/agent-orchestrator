import path from "node:path";

export function resolveDesktopStateDir(homeDir: string, isPackaged: boolean): string {
	return path.resolve(homeDir, isPackaged ? ".ao" : ".ao-dev");
}

export function isolateDesktopWorkerEnvironment(env: NodeJS.ProcessEnv, isPackaged: boolean): void {
	if (isPackaged || !env.AO_SESSION_ID) return;
	delete env.AO_DATA_DIR;
	delete env.AO_RUN_FILE;
	delete env.AO_PORT;
}
