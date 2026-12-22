import { act, renderHook, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useAccountUsagePromptStore } from "../stores/account-usage-prompt-store";
import type { AccountUsageChoice } from "../lib/account-usage-refusal";

const post = vi.hoisted(() => vi.fn());
vi.mock("../lib/host-clients", () => ({ lifecycleClientForHost: () => ({ POST: post }) }));

import { useRestoreSession } from "./useRestoreSession";

const refusal = (details: Record<string, unknown> = {}) => ({ error: {
	code: "AGENT_ACCOUNT_USAGE_EXHAUSTED", message: "Account Work has no usage left",
	details: { harness: "codex", agent: "Codex", account: { accountId: "work", accountName: "Work", liveWorkers: 0 },
		alternatives: [{ accountId: "spare", accountName: "Spare", remainingPercent: 54, liveWorkers: 0 }], allExhausted: false, ...details },
} });

function wrapper({ children }: { children: ReactNode }) {
	return <QueryClientProvider client={new QueryClient()}>{children}</QueryClientProvider>;
}

async function answer(choice: AccountUsageChoice) {
	await waitFor(() => expect(useAccountUsagePromptStore.getState().prompt).toBeDefined());
	act(() => useAccountUsagePromptStore.getState().answer(choice));
}

describe("restoring on an account with no usage left", () => {
	afterEach(() => {
		post.mockReset();
		useAccountUsagePromptStore.setState({ prompt: undefined });
	});

	it("restores a local session on the account with usage", async () => {
		post.mockResolvedValueOnce(refusal()).mockResolvedValueOnce({ data: { restoreMode: "native" } });
		const { result } = renderHook(() => useRestoreSession(), { wrapper });
		let outcome: unknown;
		const done = act(async () => { outcome = await result.current("ao-1"); });
		await answer({ kind: "switch", accountId: "spare" });
		await done;
		expect(outcome).toEqual({ status: "success" });
		expect(post.mock.calls[1][1].body).toEqual({ accountId: "spare" });
	});

	it("offers no other account for a session on a server, only Start anyway", async () => {
		post.mockResolvedValueOnce(refusal({ server: "vm" })).mockResolvedValueOnce({ data: { restoreMode: "native" } });
		const { result } = renderHook(() => useRestoreSession(), { wrapper });
		const done = act(async () => { await result.current("vm-app-1"); });
		await waitFor(() => expect(useAccountUsagePromptStore.getState().prompt?.refusal.alternatives).toEqual([]));
		await answer({ kind: "anyway" });
		await done;
		expect(post.mock.calls[1][1].body).toEqual({ allowExhaustedAccount: true });
	});

	it("cancelling restores nothing and says why", async () => {
		post.mockResolvedValueOnce(refusal());
		const { result } = renderHook(() => useRestoreSession(), { wrapper });
		let outcome: unknown;
		const done = act(async () => { outcome = await result.current("ao-1"); });
		await answer({ kind: "cancel" });
		await done;
		expect(outcome).toEqual({ status: "error", message: "Not started: Work has no usage left.", code: "AGENT_ACCOUNT_USAGE_EXHAUSTED" });
		expect(post).toHaveBeenCalledTimes(1);
	});
});
