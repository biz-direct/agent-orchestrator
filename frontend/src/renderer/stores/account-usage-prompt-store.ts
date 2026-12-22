import { create } from "zustand";
import type { AccountUsageChoice, AccountUsageRefusal } from "../lib/account-usage-refusal";

// One account-usage dialog is mounted in the shell. A start or restore that
// the daemon refused for an account with no usage left asks it here and waits
// for the person's choice.
type Prompt = { refusal: AccountUsageRefusal; resolve: (choice: AccountUsageChoice) => void };

type AccountUsagePromptState = {
	prompt: Prompt | undefined;
	ask: (refusal: AccountUsageRefusal) => Promise<AccountUsageChoice>;
	answer: (choice: AccountUsageChoice) => void;
};

export const useAccountUsagePromptStore = create<AccountUsagePromptState>((set, get) => ({
	prompt: undefined,
	ask: (refusal) => new Promise<AccountUsageChoice>((resolve) => {
		// A second refusal while one is open cancels the first: only one start waits at a time.
		get().prompt?.resolve({ kind: "cancel" });
		set({ prompt: { refusal, resolve } });
	}),
	answer: (choice) => {
		const prompt = get().prompt;
		set({ prompt: undefined });
		prompt?.resolve(choice);
	},
}));

/** Asks the shell's dialog what to do about a refusal. */
export function askAccountUsage(refusal: AccountUsageRefusal): Promise<AccountUsageChoice> {
	return useAccountUsagePromptStore.getState().ask(refusal);
}
