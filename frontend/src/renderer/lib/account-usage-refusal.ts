/**
 * The daemon refuses to start (or restore) a session on an account with no
 * usage left in a window that applies to its model, before anything starts.
 * This reads that refusal so the desktop can offer an account with usage,
 * starting anyway, or cancelling.
 */
export const ACCOUNT_USAGE_EXHAUSTED = "AGENT_ACCOUNT_USAGE_EXHAUSTED";

export type AccountUsageOption = {
	accountId: string;
	accountName?: string;
	window?: string;
	resetsAt?: string;
	remainingPercent?: number;
};

export type AccountUsageRefusal = {
	/** The agent, e.g. "codex". */
	harness: string;
	/** The agent's name for people, e.g. "Codex". */
	agent: string;
	/** The server the session would run on; empty on this computer. */
	server?: string;
	account: AccountUsageOption;
	/** Accounts of the same agent with usage left, most first. */
	alternatives: AccountUsageOption[];
	allExhausted: boolean;
	earliestReset?: AccountUsageOption;
	message: string;
};

export type AccountUsageChoice =
	| { kind: "switch"; accountId: string; server?: string }
	| { kind: "anyway" }
	| { kind: "cancel" };

function record(value: unknown): Record<string, unknown> | undefined {
	return value && typeof value === "object" && !Array.isArray(value) ? value as Record<string, unknown> : undefined;
}

function option(value: unknown): AccountUsageOption | undefined {
	const row = record(value);
	if (!row || typeof row.accountId !== "string" || row.accountId === "") return undefined;
	return {
		accountId: row.accountId,
		...(typeof row.accountName === "string" && row.accountName ? { accountName: row.accountName } : {}),
		...(typeof row.window === "string" && row.window ? { window: row.window } : {}),
		...(typeof row.resetsAt === "string" && row.resetsAt ? { resetsAt: row.resetsAt } : {}),
		...(typeof row.remainingPercent === "number" ? { remainingPercent: row.remainingPercent } : {}),
	};
}

/** Reads the refusal from an API error's code and details; undefined for any other error. */
export function accountUsageRefusal(code: string | undefined, details: unknown, message = ""): AccountUsageRefusal | undefined {
	if (code !== ACCOUNT_USAGE_EXHAUSTED) return undefined;
	const d = record(details);
	const account = option(d?.account);
	if (!d || !account) return undefined;
	const alternatives = Array.isArray(d.alternatives)
		? d.alternatives.map(option).filter((o): o is AccountUsageOption => o !== undefined)
		: [];
	const earliestReset = option(d.earliestResetAccount);
	return {
		harness: typeof d.harness === "string" ? d.harness : "",
		agent: typeof d.agent === "string" && d.agent ? d.agent : typeof d.harness === "string" ? d.harness : "",
		...(typeof d.server === "string" && d.server ? { server: d.server } : {}),
		account,
		alternatives,
		allExhausted: d.allExhausted === true || alternatives.length === 0,
		...(earliestReset ? { earliestReset } : {}),
		message,
	};
}

export function accountLabel(option: AccountUsageOption): string {
	return option.accountName || option.accountId;
}

/**
 * When a window resets, read at a glance: the clock time today, the weekday
 * and time within the week ("Tue 3:40 PM"), else the date and time.
 */
export function formatUsageReset(resetsAt: string | undefined, locale: string, now = new Date()): string | undefined {
	if (!resetsAt) return undefined;
	const at = new Date(resetsAt);
	const ms = at.getTime() - now.getTime();
	if (!Number.isFinite(at.getTime())) return undefined;
	const time: Intl.DateTimeFormatOptions = { hour: "numeric", minute: "2-digit" };
	if (ms > 0 && ms < 20 * 3_600_000 && at.getDate() === now.getDate()) return new Intl.DateTimeFormat(locale, time).format(at);
	if (ms > 0 && ms < 6 * 24 * 3_600_000) return new Intl.DateTimeFormat(locale, { weekday: "short", ...time }).format(at);
	return new Intl.DateTimeFormat(locale, { month: "short", day: "numeric", ...time }).format(at);
}
