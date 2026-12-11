import { renderHook, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { expect, it, vi } from "vitest";

const { localGet } = vi.hoisted(() => ({ localGet: vi.fn() }));
vi.mock("../lib/api-client", async (importOriginal) => ({
	...await importOriginal<typeof import("../lib/api-client")>(),
	apiClient: { GET: localGet },
	getApiBaseUrl: () => "http://127.0.0.1:4317",
}));

import { baseUrlForHost, connectedHosts, isWorkerHost } from "../lib/host-clients";
import { useWorkerHostRoute } from "./useWorkerHostRoute";

const servers = { hosts: [{ name: "vm", url: "http://192.168.1.20:3011", hostId: "h_vm", state: "connected" }] };

function wrapper({ children }: { children: ReactNode }) {
	return <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>{children}</QueryClientProvider>;
}

it("routes a remote worker to its paired server through the local daemon while mounted", async () => {
	localGet.mockResolvedValue({ data: servers });
	const { result, unmount } = renderHook(() => useWorkerHostRoute({ workerHost: { name: "vm", state: "connected" } }), { wrapper });
	expect(result.current.pending).toBe(true);
	await waitFor(() => expect(result.current).toEqual({ hostId: "h_vm", pending: false }));
	expect(localGet).toHaveBeenCalledWith("/api/v1/worker-hosts");
	expect(baseUrlForHost("h_vm")).toBe("http://127.0.0.1:4317/api/v1/worker-hosts/vm/live");
	expect(isWorkerHost("h_vm")).toBe(true);
	expect(connectedHosts()).toEqual([]);
	unmount();
	expect(baseUrlForHost("h_vm")).toBeUndefined();
});

it("leaves a local session and a server no longer paired to the local view", async () => {
	localGet.mockReset();
	localGet.mockResolvedValue({ data: servers });
	const local = renderHook(() => useWorkerHostRoute(undefined), { wrapper });
	expect(local.result.current).toEqual({ pending: false });
	expect(localGet).not.toHaveBeenCalled();

	const gone = renderHook(() => useWorkerHostRoute({ workerHost: { name: "old-box", state: "unreachable" } }), { wrapper });
	await waitFor(() => expect(gone.result.current).toEqual({ hostId: undefined, pending: false }));
	expect(baseUrlForHost("h_vm")).toBeUndefined();
});
