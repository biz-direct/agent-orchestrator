import { useEffect, useSyncExternalStore } from "react";
import { useServersQuery } from "../components/settings/ServersSection";
import { getApiBaseUrl, subscribeApiBaseUrl } from "../lib/api-client";
import { holdWorkerHost } from "../lib/host-clients";
import type { HostId } from "../lib/hosts";
import type { WorkspaceSession } from "../types/workspace";
import { useHostConnection } from "./useHostConnection";

/** The local daemon's live route to a server: it adds the server's credential, which stays in the daemon. */
export function workerHostLiveBase(apiBase: string, name: string): string {
	return `${apiBase.replace(/\/+$/, "")}/api/v1/worker-hosts/${encodeURIComponent(name)}/live`;
}

/**
 * The host a remote worker's live views are routed to: its server, found by
 * name among this computer's paired servers, as the session list names it.
 * While the caller is mounted, the server's id resolves to the local daemon's
 * live route, so the conversation, terminal, event stream and branch views
 * reach the worker through the per-session host routing every remote session
 * uses. hostId is undefined for a local session, until the route is in place,
 * and for a server no longer paired; pending is set while it is being found.
 */
export function useWorkerHostRoute(session: Pick<WorkspaceSession, "workerHost"> | undefined): { hostId?: HostId; pending: boolean } {
	const name = session?.workerHost?.name;
	const servers = useServersQuery(Boolean(name));
	const server = name ? servers.data?.find((candidate) => candidate.name === name) : undefined;
	const apiBase = useSyncExternalStore(subscribeApiBaseUrl, getApiBaseUrl, getApiBaseUrl);
	const hostId = server?.hostId || undefined;
	const url = server?.url ?? "";
	useEffect(() => {
		if (!hostId || !name || !apiBase) return;
		return holdWorkerHost({ hostId, label: name, url, base: workerHostLiveBase(apiBase, name), workerHost: name });
	}, [apiBase, hostId, name, url]);
	const { baseUrl } = useHostConnection(hostId);
	if (!name) return { pending: false };
	if (hostId && baseUrl) return { hostId, pending: false };
	return { pending: servers.isPending || Boolean(hostId && apiBase) };
}
