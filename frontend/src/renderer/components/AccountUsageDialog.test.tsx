import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { expect, test, vi } from "vitest";
import { accountUsageRefusal, formatUsageReset } from "../lib/account-usage-refusal";
import { askAccountUsage, useAccountUsagePromptStore } from "../stores/account-usage-prompt-store";
import { AccountUsageDialogView, windowName } from "./AccountUsageDialog";

const now = new Date("2026-12-21T12:00:00Z");

function refusal(details: Record<string, unknown>) {
	const parsed = accountUsageRefusal("AGENT_ACCOUNT_USAGE_EXHAUSTED", {
		harness: "codex",
		agent: "Codex",
		account: { accountId: "work", accountName: "Work", window: "Weekly", resetsAt: "2026-12-22T15:40:00Z", liveWorkers: 0 },
		alternatives: [{ accountId: "spare", accountName: "Spare", remainingPercent: 54, liveWorkers: 0 }],
		allExhausted: false,
		...details,
	}, "refused");
	if (!parsed) throw new Error("refusal not read");
	return parsed;
}

test("reads only the usage refusal", () => {
	expect(accountUsageRefusal("UNSUPPORTED_MODEL", { account: { accountId: "a" } })).toBeUndefined();
	expect(accountUsageRefusal("AGENT_ACCOUNT_USAGE_EXHAUSTED", { account: {} })).toBeUndefined();
	const read = refusal({ server: "vm" });
	expect(read).toMatchObject({ agent: "Codex", server: "vm", allExhausted: false, account: { accountId: "work", window: "Weekly" } });
	expect(read.alternatives).toEqual([{ accountId: "spare", accountName: "Spare", remainingPercent: 54 }]);
	// No alternative with usage is every account used up, whatever the flag says.
	expect(refusal({ alternatives: [] }).allExhausted).toBe(true);
});

test("formats a reset as the time today, the weekday this week, else the date", () => {
	expect(formatUsageReset(undefined, "en-US", now)).toBeUndefined();
	expect(formatUsageReset("2026-12-23T15:40:00Z", "en-US", now)).toMatch(/^Wed/);
	expect(formatUsageReset("2027-01-10T15:40:00Z", "en-US", now)).toMatch(/^Jan 10/);
});

test("offers the account with usage first, then Start anyway and Cancel", () => {
	const onAnswer = vi.fn();
	render(<AccountUsageDialogView refusal={refusal({ server: "vm" })} onAnswer={onAnswer} now={now} />);
	expect(screen.getByText("Work is out of usage")).toBeInTheDocument();
	expect(screen.getByText(/Its weekly window resets .*It runs on server vm\./)).toBeInTheDocument();
	fireEvent.click(screen.getByRole("button", { name: "Start on Spare (54% left)" }));
	expect(onAnswer).toHaveBeenLastCalledWith({ kind: "switch", accountId: "spare", server: "vm" });
	fireEvent.click(screen.getByRole("button", { name: "Start anyway" }));
	expect(onAnswer).toHaveBeenLastCalledWith({ kind: "anyway" });
	fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
	expect(onAnswer).toHaveBeenLastCalledWith({ kind: "cancel" });
});

test("says every account is used up with the earliest reset, offering only Start anyway and Cancel", async () => {
	const onAnswer = vi.fn();
	render(<AccountUsageDialogView
		refusal={refusal({ alternatives: [], allExhausted: true, earliestResetAccount: { accountId: "b", accountName: "Backup", resetsAt: "2026-12-21T15:00:00Z" } })}
		onAnswer={onAnswer}
		now={now}
	/>);
	expect(screen.getByText(/^Every Codex account is used up\. The earliest reset is .* \(Backup\)\.$/)).toBeInTheDocument();
	expect(screen.queryByRole("button", { name: /^Start on/ })).toBeNull();
	// Starting would make a worker that cannot run: Cancel is the default action.
	await waitFor(() => expect(screen.getByRole("button", { name: "Cancel" })).toHaveFocus());
	expect(screen.getByRole("button", { name: "Start anyway" })).toHaveClass("text-secondary-foreground");
	expect(screen.getByRole("button", { name: "Start anyway" })).not.toHaveClass("text-primary-foreground");
	fireEvent.click(screen.getByRole("button", { name: "Start anyway" }));
	expect(onAnswer).toHaveBeenCalledWith({ kind: "anyway" });
});

test("a start waits for the answer, and a second refusal cancels the first", async () => {
	const first = askAccountUsage(refusal({}));
	const second = askAccountUsage(refusal({ server: "vm" }));
	await expect(first).resolves.toEqual({ kind: "cancel" });
	expect(useAccountUsagePromptStore.getState().prompt?.refusal.server).toBe("vm");
	useAccountUsagePromptStore.getState().answer({ kind: "anyway" });
	await expect(second).resolves.toEqual({ kind: "anyway" });
	expect(useAccountUsagePromptStore.getState().prompt).toBeUndefined();
});

test("names a window as a common noun, except in German", () => {
	expect(windowName("Weekly", "en")).toBe("weekly");
	expect(windowName("Session (5h)", "fr")).toBe("session (5h)");
	expect(windowName("Weekly", "de")).toBe("Weekly");
});
