import createClient from "openapi-fetch";
import type { paths } from "../../api/schema";
import { aoBridge } from "./bridge";
import { apiClient, reportingFetch } from "./api-client";
import { markApiError, withApiErrorOwnership } from "./reported-errors";
import { LOCAL_HOST, type HostId } from "./hosts";

/**
 * A host this renderer can route a session's requests to. `workerHost` names
 * the server a remote worker runs on: its base is the local daemon's live
 * route for that server (/api/v1/worker-hosts/{name}/live), which adds the
 * server's credential, so the credential never reaches the renderer.
 */
type ConnectedHost = { hostId: HostId; label: string; url: string; base: string; workerHost?: string };
const hosts = new Map<HostId, ConnectedHost>();
const clients = new Map<HostId, ReturnType<typeof createClient<paths>>>();
const listeners = new Set<() => void>();
let snapshot: HostId[] = [];
let streamed: HostId[] = [];

function publish(): void {
	snapshot = [...hosts.values()].filter((host) => !host.workerHost).map((host) => host.hostId);
	streamed = [...hosts.keys()];
	for (const listener of listeners) listener();
}

/**
 * The connected remote AO hosts, whose projects and sessions the app lists.
 * A worker host is not one: its remote workers are already in the local list.
 */
export function connectedHosts(): HostId[] {
	return snapshot;
}

/** Every host whose events the app follows: the connected hosts and the open remote workers' servers. */
export function streamedHosts(): HostId[] {
	return streamed;
}

/** Whether a host id is a server reached for a remote worker (see ConnectedHost). */
export function isWorkerHost(hostId?: HostId): boolean {
	return Boolean(hostId && hosts.get(hostId)?.workerHost);
}

const workerHostHolds = new Map<HostId, number>();

/**
 * Route a remote worker's views to its server while something holds it; the
 * returned release drops the route when the last holder lets go. A connected
 * remote AO host with the same id keeps its own route.
 */
export function holdWorkerHost(host: Required<ConnectedHost>): () => void {
	workerHostHolds.set(host.hostId, (workerHostHolds.get(host.hostId) ?? 0) + 1);
	const current = hosts.get(host.hostId);
	if (!current || (current.workerHost && (current.base !== host.base || current.label !== host.label || current.url !== host.url))) {
		if (current?.base !== host.base) clients.delete(host.hostId);
		hosts.set(host.hostId, host);
		publish();
	}
	let released = false;
	return () => {
		if (released) return;
		released = true;
		const left = (workerHostHolds.get(host.hostId) ?? 1) - 1;
		if (left > 0) {
			workerHostHolds.set(host.hostId, left);
			return;
		}
		workerHostHolds.delete(host.hostId);
		if (!hosts.get(host.hostId)?.workerHost) return;
		hosts.delete(host.hostId);
		clients.delete(host.hostId);
		publish();
	};
}

export function subscribeConnectedHosts(listener: () => void): () => void {
	listeners.add(listener);
	return () => listeners.delete(listener);
}

export function baseUrlForHost(hostId: HostId): string | undefined {
	return hosts.get(hostId)?.base;
}

export function connectedHost(hostId: HostId): Readonly<ConnectedHost> | undefined {
	return hosts.get(hostId);
}

export function isQuickTunnelHost(hostId: HostId): boolean {
	const url = hosts.get(hostId)?.url;
	return Boolean(url && new URL(url).hostname.endsWith(".trycloudflare.com"));
}

export function labelForHost(hostId: HostId): string | undefined {
	return hosts.get(hostId)?.label;
}

export function clientForHost(hostId: HostId) {
	if (hostId === LOCAL_HOST) throw new Error("local is not a remote host");
	const host = hosts.get(hostId);
	if (!host) {
		const error = new Error(`Host ${hostId} is not connected`);
		markApiError(error);
		throw error;
	}
	let client = clients.get(hostId);
	if (!client) {
		client = withApiErrorOwnership(createClient<paths>({ baseUrl: host.base, fetch: reportingFetch }));
		clients.set(hostId, client);
	}
	return client;
}

/** Resolve the daemon that owns a session at the point a request is made. */
export function clientForSessionHost(hostId?: HostId) {
	return hostId && hostId !== LOCAL_HOST ? clientForHost(hostId) : apiClient;
}

/**
 * The daemon that kills or restores a session. A remote worker's lifecycle
 * goes through this computer's daemon, which forwards it to the server and
 * keeps its index of remote workers current; anything else goes to its host.
 */
export function lifecycleClientForHost(hostId?: HostId) {
	return isWorkerHost(hostId) ? apiClient : clientForSessionHost(hostId);
}

export async function connectHost(url: string, hostId?: HostId, shouldAdopt: () => boolean = () => true): Promise<ConnectedHost> {
	const host = await aoBridge.remotes.connect(url, hostId);
	if (!shouldAdopt()) return host;
	let replaced = false;
	for (const [oldId, oldHost] of hosts) {
		if (oldId !== host.hostId && oldHost.url === host.url) {
			hosts.delete(oldId);
			clients.delete(oldId);
			replaced = true;
		}
	}
	const previous = hosts.get(host.hostId);
	if (previous?.base !== host.base) clients.delete(host.hostId);
	hosts.set(host.hostId, host);
	if (replaced || !previous || previous.base !== host.base || previous.label !== host.label || previous.url !== host.url) publish();
	return host;
}

export async function disconnectHost(hostId: HostId): Promise<void> {
	const host = hosts.get(hostId);
	if (!host) return;
	hosts.delete(hostId);
	clients.delete(hostId);
	publish();
	await aoBridge.remotes.disconnect(host.url);
}
