import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, expect, it, vi } from "vitest";
import { useUiStore } from "../../stores/ui-store";
import { useHostUpdateStore } from "../../hooks/useHostUpdates";

const saved = vi.hoisted(() => ({ entries: [] as Array<{ hostId: string; label: string; url: string }> }));
const account = vi.hoisted(() => ({ status: "authenticated" as "authenticated" | "unauthenticated" }));
const remotes = vi.hoisted(() => ({
	list: vi.fn(async () => saved.entries),
	add: vi.fn(async ({ label, url }: { label: string; url: string }) => {
		saved.entries = [{ hostId: "box-a", label, url }];
		return "online" as "online" | "incompatible";
	}),
	findPairingAddress: vi.fn(async (urls: string[], _hostId: string): Promise<{ url: string } | { problem: "wrong-host" | "offline" | "incompatible" }> => ({ url: urls[0] })),
	connect: vi.fn(async (url: string) => ({ hostId: "box-a", label: "Box A", url, base: "http://127.0.0.1:4000" })),
	disconnect: vi.fn(async () => undefined),
	remove: vi.fn(async () => undefined),
	checkHostUpdate: vi.fn(async (_url: string) => "0.15.3"),
	startHostUpdate: vi.fn(async (_url: string, _version?: string) => ({ version: "0.14.10", supported: true, method: "app" as const, state: "updating" as const })),
	update: vi.fn(async (_oldUrl: string, changes: { label?: string; url?: string }) => {
		saved.entries = saved.entries.map((host) => ({ ...host, label: changes.label ?? host.label, url: changes.url ?? host.url }));
		return "online" as const;
	}),
}));
vi.mock("../../lib/bridge", () => ({ aoBridge: { remotes } }));
vi.mock("../../lib/cloud-session", () => ({ useCloudSession: () => ({ status: account.status, signIn: vi.fn() }) }));
vi.mock("../../hooks/useCloudLocalAuth", () => ({ useCloudLocalAuth: () => ({ available: false }) }));
vi.mock("../../hooks/useSettings", () => ({ useSettings: () => ({ settings: { cloudControlPlaneUrl: "" } }) }));
const localUpdate = vi.hoisted(() => ({ status: { state: "idle" } as { state: string; version?: string } }));
vi.mock("../../hooks/useUpdateStatus", () => ({ useUpdateStatus: () => localUpdate.status }));

import { forkPolicy } from "../../lib/fork-policy";
import { buildPairingOffer, PAIRING_LINK_BASE, pairingCodeUrl } from "../../lib/pairing-payload";
import { RemoteHostsSettings } from "./RemoteHostsSettings";

const renderSettings = () => render(<QueryClientProvider client={new QueryClient()}><RemoteHostsSettings /></QueryClientProvider>);

afterEach(() => {
	account.status = "authenticated";
	saved.entries = [];
	useUiStore.setState({ remoteHosts: false });
	remotes.connect.mockClear();
	remotes.list.mockClear();
	remotes.add.mockClear();
	remotes.findPairingAddress.mockClear();
	remotes.update.mockClear();
	remotes.remove.mockClear();
	remotes.checkHostUpdate.mockClear();
	remotes.startHostUpdate.mockClear();
});

it("lists saved hosts and offers Add host with no account", async () => {
	account.status = "unauthenticated";
	saved.entries = [{ hostId: "box-a", label: "Box A", url: "http://box-a:3001" }];
	renderSettings();
	expect(await screen.findByRole("button", { name: "Edit Box A" })).toBeVisible();
	expect(screen.queryByRole("button", { name: "Sign in" })).toBeNull();
	fireEvent.change(screen.getByRole("textbox", { name: "Name" }), { target: { value: "Mac mini" } });
	fireEvent.change(screen.getByRole("textbox", { name: "Address" }), { target: { value: "http://mini:3011" } });
	fireEvent.change(screen.getByLabelText("Pairing code or password"), { target: { value: "ABCD2345" } });
	fireEvent.click(screen.getByRole("button", { name: "Add host" }));
	await waitFor(() => expect(remotes.add).toHaveBeenCalledWith({ label: "Mac mini", url: "http://mini:3011", password: "ABCD2345" }));
});

it("with Orchestrator Cloud off, asks before saving a plain-HTTP public address, saves nothing on cancel, and saves https and private addresses at once", async () => {
	forkPolicy.cloud = false;
	account.status = "unauthenticated";
	renderSettings();
	const fill = (url: string) => {
		fireEvent.change(screen.getByRole("textbox", { name: "Name" }), { target: { value: "Mac mini" } });
		fireEvent.change(screen.getByRole("textbox", { name: "Address" }), { target: { value: url } });
		fireEvent.change(screen.getByLabelText("Pairing code or password"), { target: { value: "ABCD2345" } });
		fireEvent.click(screen.getByRole("button", { name: "Add host" }));
	};
	fill("http://203.0.113.7:3011");
	fireEvent.click(within(await screen.findByRole("dialog", { name: "Connect without encryption?" })).getByRole("button", { name: "Cancel" }));
	await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
	expect(remotes.add).not.toHaveBeenCalled();

	fireEvent.click(screen.getByRole("button", { name: "Add host" }));
	fireEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Save anyway" }));
	await waitFor(() => expect(remotes.add).toHaveBeenCalledWith({ label: "Mac mini", url: "http://203.0.113.7:3011", password: "ABCD2345" }));

	for (const url of ["http://192.168.1.20:3011", "http://100.101.102.103:3011", "http://[fe80::1]:3011", "https://quiet-river.trycloudflare.com"]) {
		remotes.add.mockClear();
		fill(url);
		await waitFor(() => expect(remotes.add).toHaveBeenCalledWith({ label: "Mac mini", url, password: "ABCD2345" }));
		expect(screen.queryByRole("dialog")).toBeNull();
	}
	expect(await screen.findByText(/^Temporary public tunnel: Cloudflare decrypts this connection/)).toBeVisible();
});

it("does not connect a newly paired host after Remote hosts is turned off", async () => {
	useUiStore.setState({ remoteHosts: true });
	let finishAdd: ((health: "online") => void) | undefined;
	remotes.add.mockImplementationOnce(() => new Promise((resolve) => { finishAdd = resolve; }));
	renderSettings();
	fireEvent.change(screen.getByRole("textbox", { name: "Name" }), { target: { value: "Box A" } });
	fireEvent.change(screen.getByRole("textbox", { name: "Address" }), { target: { value: "http://box-a:3001" } });
	fireEvent.change(screen.getByLabelText("Pairing code or password"), { target: { value: "secret123" } });
	const submit = screen.getByRole("button", { name: "Add host" });
	fireEvent.click(submit);
	expect(submit).toBeDisabled();
	act(() => useUiStore.setState({ remoteHosts: false }));
	await act(async () => finishAdd?.("online"));
	await waitFor(() => expect(screen.getByRole("textbox", { name: "Name" })).toHaveValue(""));
	expect(remotes.connect).not.toHaveBeenCalled();
});

it("pairs a host and shows it in the saved-host list", async () => {
	renderSettings();
	expect(screen.getByRole("switch", { name: "Connect to remote hosts" })).toHaveAttribute("aria-checked", "false");
	fireEvent.change(screen.getByRole("textbox", { name: "Name" }), { target: { value: "Box A" } });
	fireEvent.change(screen.getByRole("textbox", { name: "Address" }), { target: { value: "http://box-a:3001" } });
	fireEvent.change(screen.getByLabelText("Pairing code or password"), { target: { value: "secret123" } });
	fireEvent.click(screen.getByRole("button", { name: "Add host" }));
	await waitFor(() => expect(screen.getByText("Box A")).toBeVisible());
	expect(screen.getByRole("switch", { name: "Connect to remote hosts" })).toHaveAttribute("aria-checked", "true");
	expect(remotes.add).toHaveBeenCalledWith({ label: "Box A", url: "http://box-a:3001", password: "secret123" });
	expect(screen.getByLabelText("Pairing code or password")).toHaveAttribute("type", "password");
});

it("explains an incompatible host without adding it", async () => {
	remotes.add.mockResolvedValueOnce("incompatible");
	renderSettings();
	fireEvent.change(screen.getByRole("textbox", { name: "Name" }), { target: { value: "Box A" } });
	fireEvent.change(screen.getByRole("textbox", { name: "Address" }), { target: { value: "http://box-a:3001" } });
	fireEvent.change(screen.getByLabelText("Pairing code or password"), { target: { value: "secret123" } });
	fireEvent.click(screen.getByRole("button", { name: "Add host" }));
	await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent("Update Orchestrator"));
	expect(saved.entries).toEqual([]);
});

it("explains how to re-pair a saved host without an identity", async () => {
	saved.entries = [{ hostId: "", label: "Old Box", url: "http://old-box:3001" }];
	renderSettings();
	await screen.findByText(/Old Box/);
	expect(screen.getByText(/edit this host and enter its connection password/i)).toBeVisible();
	fireEvent.click(screen.getByRole("button", { name: "Edit Old Box" }));
	expect(screen.getByLabelText("Pairing code or password")).toBeRequired();
	fireEvent.change(screen.getByLabelText("Pairing code or password"), { target: { value: "new-secret" } });
	fireEvent.click(screen.getByRole("button", { name: "Save host" }));
	await waitFor(() => expect(remotes.add).toHaveBeenCalledWith({
		label: "Old Box",
		url: "http://old-box:3001",
		password: "new-secret",
	}));
	expect(remotes.update).not.toHaveBeenCalled();
});

it("edits a saved host without reading or replacing its password", async () => {
	saved.entries = [{ hostId: "box-a", label: "Box A", url: "http://box-a:3001" }];
	renderSettings();
	await screen.findByRole("button", { name: "Edit Box A" });
	fireEvent.click(screen.getByRole("button", { name: "Edit Box A" }));
	expect(screen.getByLabelText("Pairing code or password")).toHaveValue("");
	expect(screen.getByLabelText("Pairing code or password")).not.toBeRequired();
	fireEvent.change(screen.getByRole("textbox", { name: "Name" }), { target: { value: "Office" } });
	fireEvent.change(screen.getByRole("textbox", { name: "Address" }), { target: { value: "http://office:3011" } });
	fireEvent.click(screen.getByRole("button", { name: "Save host" }));
	await waitFor(() => expect(remotes.update).toHaveBeenCalledWith("http://box-a:3001", {
		label: "Office",
		url: "http://office:3011",
	}));
	expect(await screen.findByText("Office")).toBeVisible();
});

it("requires confirmation before forgetting a host", async () => {
	saved.entries = [{ hostId: "box-a", label: "Box A", url: "http://box-a:3001" }];
	remotes.remove.mockImplementationOnce(async () => { saved.entries = []; });
	renderSettings();
	fireEvent.click(await screen.findByRole("button", { name: "Remove Box A" }));
	expect(remotes.remove).not.toHaveBeenCalled();
	expect(screen.getByText(/Sessions keep running on that host/i)).toBeVisible();
	fireEvent.click(screen.getByRole("button", { name: "Remove" }));
	await waitFor(() => expect(remotes.remove).toHaveBeenCalledWith("http://box-a:3001"));
	expect(await screen.findByText("No hosts yet. Add one below.")).toBeVisible();
});

it("shows each saved host's version with its update button and the auto-update switch", async () => {
	saved.entries = [{ hostId: "box-a", label: "Box A", url: "http://box-a:3001" }];
	useHostUpdateStore.setState({ localVersion: "0.15.0", byUrl: { "http://box-a:3001": { view: { version: "0.14.10", supported: true, state: "idle" } } } });
	useUiStore.setState({ autoUpdateRemoteHosts: false });
	renderSettings();
	await waitFor(() => expect(screen.getByText("Box A")).toBeVisible());
	expect(screen.getByText("· v0.14.10 →", { exact: false })).toBeVisible();
	expect(screen.getByText("v0.15.0")).toBeVisible();
	expect(screen.getByRole("button", { name: "Update Box A" })).toBeVisible();
	const autoUpdate = screen.getByRole("switch", { name: "Auto update remote hosts" });
	expect(autoUpdate).toHaveAttribute("aria-checked", "false");
	fireEvent.click(autoUpdate);
	expect(useUiStore.getState().autoUpdateRemoteHosts).toBe(true);
	expect(localStorage.getItem("ao.autoUpdateRemoteHosts")).toBe("true");
	useHostUpdateStore.setState({ byUrl: {} });
});

it("asks a computer running the desktop app which version it installs, then confirms that version", async () => {
	saved.entries = [{ hostId: "studio", label: "Studio Mac", url: "http://studio:3011" }];
	useHostUpdateStore.setState({ localVersion: "0.15.4", byUrl: { "http://studio:3011": { view: { version: "0.14.10", supported: true, method: "app", state: "idle" } } } });
	renderSettings();
	expect(await screen.findByText("· v0.14.10 · this computer v0.15.4", { exact: false })).toBeVisible();
	expect(screen.queryByText("v0.15.4")).toBeNull();
	fireEvent.click(screen.getByRole("button", { name: "Update Studio Mac" }));
	expect(remotes.checkHostUpdate).toHaveBeenCalledWith("http://studio:3011");
	expect(await screen.findByText("Update Orchestrator on Studio Mac to v0.15.3?")).toBeVisible();
	expect(remotes.startHostUpdate).not.toHaveBeenCalled();
	expect(screen.getByText("The app closes and relaunches on that computer. Its agents keep running.")).toBeVisible();
	fireEvent.click(screen.getByRole("button", { name: "Update" }));
	await waitFor(() => expect(remotes.startHostUpdate).toHaveBeenCalledWith("http://studio:3011", "0.15.3"));
	useHostUpdateStore.setState({ byUrl: {} });
});

it("shows why a computer running the desktop app named no version, and asks again on Retry", async () => {
	saved.entries = [{ hostId: "studio", label: "Studio Mac", url: "http://studio:3011" }];
	useHostUpdateStore.setState({ localVersion: "0.15.4", byUrl: { "http://studio:3011": { view: { version: "0.14.10", supported: true, method: "app", state: "idle" } } } });
	remotes.checkHostUpdate.mockRejectedValueOnce(new Error("Error invoking remote method 'remotes:checkHostUpdate': Error: No newer version is available for that computer."));
	renderSettings();
	fireEvent.click(await screen.findByRole("button", { name: "Update Studio Mac" }));
	expect((await screen.findByRole("alert")).textContent).toBe("No newer version is available for that computer.");
	expect(screen.queryByText(/Update Orchestrator on Studio Mac to/)).toBeNull();
	expect(remotes.startHostUpdate).not.toHaveBeenCalled();
	fireEvent.click(screen.getByRole("button", { name: "Update Studio Mac" }));
	expect(await screen.findByText("Update Orchestrator on Studio Mac to v0.15.3?")).toBeVisible();
	expect(remotes.checkHostUpdate).toHaveBeenCalledTimes(2);
	useHostUpdateStore.setState({ byUrl: {} });
});

it("asks one computer at a time, so an answer cannot change an open confirmation", async () => {
	saved.entries = [{ hostId: "studio", label: "Studio Mac", url: "http://studio:3011" }, { hostId: "office", label: "Office Mac", url: "http://office:3011" }];
	const app = { version: "0.14.10", supported: true, method: "app" as const, state: "idle" as const };
	useHostUpdateStore.setState({ localVersion: "0.15.4", byUrl: { "http://studio:3011": { view: app }, "http://office:3011": { view: app } } });
	let answerStudio: (version: string) => void = () => {};
	remotes.checkHostUpdate.mockImplementationOnce(() => new Promise<string>((resolve) => { answerStudio = resolve; }));
	renderSettings();
	fireEvent.click(await screen.findByRole("button", { name: "Update Studio Mac" }));
	const office = screen.getByRole("button", { name: "Update Office Mac" });
	expect(office).toBeDisabled();
	fireEvent.click(office);
	expect(remotes.checkHostUpdate).toHaveBeenCalledTimes(1);
	await act(async () => answerStudio("0.15.3"));
	expect(await screen.findByText("Update Orchestrator on Studio Mac to v0.15.3?")).toBeVisible();
	useHostUpdateStore.setState({ byUrl: {} });
});

it("labels the comparison with the version this computer runs, not one it has only downloaded", async () => {
	saved.entries = [{ hostId: "studio", label: "Studio Mac", url: "http://studio:3011" }];
	useHostUpdateStore.setState({ localVersion: "0.15.0", byUrl: { "http://studio:3011": { view: { version: "0.14.10", supported: true, method: "app", state: "idle" } } } });
	localUpdate.status = { state: "downloaded", version: "0.15.1" };
	renderSettings();
	expect(await screen.findByText("· v0.14.10 · this computer v0.15.0", { exact: false })).toBeVisible();
	expect(screen.queryByText(/0\.15\.1/)).toBeNull();
	localUpdate.status = { state: "idle" };
	useHostUpdateStore.setState({ byUrl: {} });
});

it("names the newer release this computer has downloaded as a self-hosted host's target", async () => {
	saved.entries = [{ hostId: "box-a", label: "Box A", url: "http://box-a:3001" }];
	useHostUpdateStore.setState({ localVersion: "0.15.0", byUrl: { "http://box-a:3001": { view: { version: "0.14.10", supported: true, method: "service", state: "idle" } } } });
	localUpdate.status = { state: "downloaded", version: "0.15.1" };
	renderSettings();
	expect(await screen.findByText("v0.15.1")).toBeVisible();
	fireEvent.click(screen.getByRole("button", { name: "Update Box A" }));
	await waitFor(() => expect(remotes.startHostUpdate).toHaveBeenCalledWith("http://box-a:3001"));
	expect(remotes.checkHostUpdate).not.toHaveBeenCalled();
	localUpdate.status = { state: "idle" };
	useHostUpdateStore.setState({ byUrl: {} });
});

it("with Orchestrator Cloud off, fills the form from a pasted pairing link, asks before its plain-HTTP public address, and pairs only with the computer it names", async () => {
	forkPolicy.cloud = false;
	account.status = "unauthenticated";
	renderSettings();
	const linkField = screen.getByRole("textbox", { name: "Pairing link" });
	const name = screen.getByRole("textbox", { name: "Name" });
	const address = screen.getByRole("textbox", { name: "Address" });

	fireEvent.change(linkField, { target: { value: "https://example.com/pair#abc" } });
	expect(await screen.findByText("This is not a pairing link. Copy it again on the other computer.")).toBeVisible();
	expect(name).toHaveValue("");
	expect(address).toHaveValue("");
	expect(remotes.findPairingAddress).not.toHaveBeenCalled();

	const link = pairingCodeUrl(buildPairingOffer({
		hostId: "h_mini", name: "Dhruv’s Mac mini", platform: "", password: "ABCD2345",
		endpoints: [
			{ kind: "tailscale", host: "mini.tail1234.ts.net", port: 443, secure: true },
			{ kind: "lan", host: "203.0.113.7", port: 3011, secure: false },
		],
	}), PAIRING_LINK_BASE);
	fireEvent.change(linkField, { target: { value: link } });
	expect(await screen.findByText("Filled in from the pairing link. Choose Add host to pair.")).toBeVisible();
	expect(remotes.findPairingAddress).toHaveBeenCalledExactlyOnceWith(["http://203.0.113.7:3011", "https://mini.tail1234.ts.net"], "h_mini");
	expect(name).toHaveValue("Dhruv’s Mac mini");
	expect(address).toHaveValue("http://203.0.113.7:3011");
	expect(linkField).toHaveValue("");

	fireEvent.click(screen.getByRole("button", { name: "Add host" }));
	fireEvent.click(within(await screen.findByRole("dialog", { name: "Connect without encryption?" })).getByRole("button", { name: "Save anyway" }));
	await waitFor(() => expect(remotes.add).toHaveBeenCalledExactlyOnceWith({ label: "Dhruv’s Mac mini", url: "http://203.0.113.7:3011", password: "ABCD2345", hostId: "h_mini" }));

	remotes.add.mockResolvedValueOnce("wrong-host" as "online");
	remotes.findPairingAddress.mockResolvedValueOnce({ problem: "wrong-host" });
	fireEvent.change(linkField, { target: { value: link } });
	expect(await screen.findByText("A different computer answers at this link's address. Nothing was sent to it.")).toBeVisible();
	fireEvent.click(screen.getByRole("button", { name: "Add host" }));
	fireEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Save anyway" }));
	await waitFor(() => expect(screen.getAllByRole("alert").map((alert) => alert.textContent)).toContain("A different computer answers at this link's address. Nothing was sent to it."));
	expect(saved.entries).toHaveLength(1);

	fireEvent.change(name, { target: { value: "Build box" } });
	fireEvent.change(address, { target: { value: "http://192.168.1.20:3011" } });
	fireEvent.change(screen.getByLabelText("Pairing code or password"), { target: { value: "WXYZ6789" } });
	expect(screen.queryByText("A different computer answers at this link's address. Nothing was sent to it.")).toBeNull();
	fireEvent.click(screen.getByRole("button", { name: "Add host" }));
	await waitFor(() => expect(remotes.add).toHaveBeenLastCalledWith({ label: "Build box", url: "http://192.168.1.20:3011", password: "WXYZ6789" }));

	let answer: (value: { url: string }) => void = () => {};
	remotes.findPairingAddress.mockReturnValueOnce(new Promise((resolve) => { answer = resolve; }));
	fireEvent.change(linkField, { target: { value: link } });
	expect(await screen.findByText("Checking which address reaches that computer…")).toBeVisible();
	fireEvent.change(address, { target: { value: "http://192.168.1.30:3011" } });
	answer({ url: "https://mini.tail1234.ts.net" });
	await waitFor(() => expect(screen.queryByText("Checking which address reaches that computer…")).toBeNull());
	expect(address).toHaveValue("http://192.168.1.30:3011");
});
