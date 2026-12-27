export type StartAtLoginProblem = "command" | "notVerified" | "notEnabled" | "conflict";

export type StartAtLoginView =
	| { state: "unsupported" }
	| { state: "installed" }
	| { state: "notInstalled" }
	| { state: "failed"; installed: boolean; problem: StartAtLoginProblem; detail?: string };
