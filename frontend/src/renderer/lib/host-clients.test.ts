// @vitest-environment node
import { afterEach, expect, it, vi } from "vitest";

const remotes = vi.hoisted(() => ({ connect: vi.fn(), disconnect: vi.fn(async () => undefined) }));
vi.mock("./bridge", () => ({ aoBridge: { remotes } }));
const local = vi.hoisted(() => ({ client: { GET: vi.fn(), POST: vi.fn() } }));
vi.mock("./api-client", async (importOriginal) => ({ ...await importOriginal<typeof import("./api-client")>(), apiClient: local.client }));

import { baseUrlForHost, clientForHost, connectHost, connectedHosts, disconnectHost, holdWorkerHost, isQuickTunnelHost, isWorkerHost, lifecycleClientForHost, streamedHosts, subscribeConnectedHosts } from "./host-clients";

afterEach(async () => {
	for (const hostId of connectedHosts()) await disconnectHost(hostId);
	remotes.connect.mockReset();
});

it("never treats the local sentinel as a remote host", () => {
	expect(() => clientForHost("local")).toThrow(/not a remote host/);
});

it("re-pairing an address removes its old host identity from the active map", async () => {
	const url = "http://box:3001";
	remotes.connect
		.mockResolvedValueOnce({ hostId: "h_old", label: "Box", url, base: "http://127.0.0.1:4000/old" })
		.mockResolvedValueOnce({ hostId: "h_new", label: "Box", url, base: "http://127.0.0.1:4001/new" });
	await connectHost(url);
	await connectHost(url);
	expect(connectedHosts()).toEqual(["h_new"]);
});

it("recognizes only a connected Cloudflare quick-tunnel hostname", async () => {
	remotes.connect.mockResolvedValue({ hostId: "h_tunnel", label: "Tunnel", url: "https://box.trycloudflare.com", base: "http://127.0.0.1:4000" });
	await connectHost("https://box.trycloudflare.com");
	expect(isQuickTunnelHost("h_tunnel")).toBe(true);
	expect(isQuickTunnelHost("missing")).toBe(false);
	remotes.connect.mockResolvedValue({ hostId: "h_direct", label: "Direct", url: "https://box.trycloudflare.com.evil.example", base: "http://127.0.0.1:4001" });
	await connectHost("https://box.trycloudflare.com.evil.example");
	expect(isQuickTunnelHost("h_direct")).toBe(false);
});

it("publishes an endpoint change even when its loopback proxy keeps the same base", async () => {
	const changed = vi.fn();
	const stop = subscribeConnectedHosts(changed);
	remotes.connect.mockResolvedValue({ hostId: "h_box", label: "Box", url: "http://box:3001", base: "http://127.0.0.1:4000" });
	await connectHost("http://box:3001");
	changed.mockClear();
	remotes.connect.mockResolvedValue({ hostId: "h_box", label: "Box", url: "https://box.trycloudflare.com", base: "http://127.0.0.1:4000" });
	await connectHost("https://box.trycloudflare.com");
	expect(changed).toHaveBeenCalledOnce();
	expect(isQuickTunnelHost("h_box")).toBe(true);
	stop();
});

const VM = { hostId: "h_vm", label: "vm", url: "http://192.168.1.20:3011", base: "http://127.0.0.1:4317/api/v1/worker-hosts/vm/live", workerHost: "vm" };

it("routes a remote worker's server through the local daemon while held, without listing it as a remote host", () => {
	const changed = vi.fn();
	const stop = subscribeConnectedHosts(changed);
	const release = holdWorkerHost(VM);
	expect(baseUrlForHost("h_vm")).toBe(VM.base);
	expect(isWorkerHost("h_vm")).toBe(true);
	// Its workers are already in the local list; only its events are followed.
	expect(connectedHosts()).toEqual([]);
	expect(streamedHosts()).toEqual(["h_vm"]);
	expect(changed).toHaveBeenCalledOnce();
	release();
	expect(baseUrlForHost("h_vm")).toBeUndefined();
	expect(streamedHosts()).toEqual([]);
	stop();
});

it("keeps a server's route until its last holder lets go", () => {
	const first = holdWorkerHost(VM);
	const second = holdWorkerHost(VM);
	first();
	first();
	expect(baseUrlForHost("h_vm")).toBe(VM.base);
	second();
	expect(baseUrlForHost("h_vm")).toBeUndefined();
});

it("kills and restores a remote worker through this computer's daemon, and a remote host's session on that host", async () => {
	const release = holdWorkerHost(VM);
	expect(lifecycleClientForHost("h_vm")).toBe(local.client);
	remotes.connect.mockResolvedValue({ hostId: "h_box", label: "Box", url: "http://box:3001", base: "http://127.0.0.1:4000" });
	await connectHost("http://box:3001");
	expect(lifecycleClientForHost("h_box")).toBe(clientForHost("h_box"));
	expect(lifecycleClientForHost(undefined)).toBe(local.client);
	release();
});

it("leaves a connected remote host's own route alone when a server with its id is released", async () => {
	remotes.connect.mockResolvedValue({ hostId: "h_vm", label: "Box", url: "http://box:3001", base: "http://127.0.0.1:4000" });
	const release = holdWorkerHost(VM);
	await connectHost("http://box:3001");
	release();
	expect(baseUrlForHost("h_vm")).toBe("http://127.0.0.1:4000");
	expect(isWorkerHost("h_vm")).toBe(false);
});
