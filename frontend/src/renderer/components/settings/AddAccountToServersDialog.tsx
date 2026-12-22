import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import type { TFunction } from "i18next";
import type { components } from "../../../api/schema";
import { AoError } from "../../../../../packages/shared/telemetry/ao-error";
import { apiClient, apiErrorCode, apiErrorDetails } from "../../lib/api-client";
import { Button } from "../ui/button";
import { Checkbox } from "../ui/checkbox";
import {
	Dialog,
	DialogContent,
	DialogDescription,
	DialogTitle,
	settingsDialogBodyClass,
	settingsDialogContentClass,
	settingsDialogFooterClass,
	settingsDialogHeaderClass,
} from "../ui/dialog";
import { OpenServerSignInPage, SERVER_SIGN_IN_POLL_MS, ServerSignInCode } from "./ServerSignInCode";

type Operation = components["schemas"]["WorkerHostAccountAdd"];
type Result =
	| { status: "added" | "signedInAgain" | "expired" | "failed"; reason?: "update" | "unreachable" }
	| { status: "mismatch"; expected: string; actual: string; cleanupUnconfirmed: boolean }
	| { status: "workspaceMismatch"; expected: string };
type Run = { controller: AbortController; cancelRequested: boolean };
const startPath = "/api/v1/worker-hosts/{name}/accounts/add";
const operationPath = "/api/v1/worker-hosts/{name}/accounts/add/{operationId}";

function failedResult(error: unknown): Result {
	const code = apiErrorCode(error);
	if (code === "WORKER_HOST_ACCOUNT_CODE_EXPIRED") return { status: "expired" };
	if (code === "WORKER_HOST_ACCOUNT_MISMATCH") {
		const details = apiErrorDetails(error);
		const expected = typeof details?.expectedEmail === "string" ? details.expectedEmail : "";
		if (details?.workspaceMismatch === true) return { status: "workspaceMismatch", expected };
		return {
			status: "mismatch",
			expected,
			actual: typeof details?.actualEmail === "string" ? details.actualEmail : "",
			cleanupUnconfirmed: details?.cleanupUnconfirmed === true,
		};
	}
	return {
		status: "failed",
		reason: code === "WORKER_HOST_NEEDS_UPDATE" ? "update" : code === "WORKER_HOST_UNREACHABLE" ? "unreachable" : undefined,
	};
}

function resultLabel(result: Result, t: TFunction) {
	switch (result.status) {
		case "added": return t("settings.serverAccountAdd.added");
		case "signedInAgain": return t("settings.serverAccountAdd.signedInAgain");
		case "expired": return t("settings.servers.signInExpired");
		case "workspaceMismatch": return t("settings.serverAccountAdd.workspaceMismatch", { expected: result.expected });
		case "mismatch":
			return [
				result.actual
					? t("settings.serverAccountAdd.mismatch", { expected: result.expected, actual: result.actual })
					: t("settings.serverAccountAdd.mismatchUnknown", { expected: result.expected }),
				result.cleanupUnconfirmed ? t("settings.serverAccountAdd.cleanupUnconfirmed") : null,
			].filter(Boolean).join(" ");
		case "failed":
			if (result.reason === "update") return t("settings.serverAccountAdd.needsUpdate");
			if (result.reason === "unreachable") return t("settings.serverAccountAdd.unreachable");
			return t("settings.serverAccountAdd.failed");
	}
}

function waitForPoll(signal: AbortSignal): Promise<void> {
	return new Promise((resolve) => {
		const finish = () => {
			window.clearTimeout(timer);
			signal.removeEventListener("abort", finish);
			resolve();
		};
		const timer = window.setTimeout(finish, SERVER_SIGN_IN_POLL_MS);
		signal.addEventListener("abort", finish, { once: true });
	});
}

export function AddAccountToServersDialog({ account, label, hosts, initialSelected = [], trigger, onClose }: {
	account: string;
	label: string;
	hosts: string[];
	initialSelected?: string[];
	trigger: HTMLButtonElement;
	onClose: () => void;
}) {
	const { t } = useTranslation();
	const [selected, setSelected] = useState<string[]>(initialSelected);
	const [queue, setQueue] = useState<string[]>([]);
	const [results, setResults] = useState<Record<string, Result>>({});
	const [active, setActive] = useState<{ name: string; operation?: Operation }>();
	const [expiredIndex, setExpiredIndex] = useState<number>();
	const [cancelling, setCancelling] = useState(false);
	const [cancelUnconfirmed, setCancelUnconfirmed] = useState(false);
	const running = useRef<Run | null>(null);

	useEffect(() => () => running.current?.controller.abort(), []);

	async function addOnServer(name: string, signal: AbortSignal): Promise<{ result?: Result; cleanupUnconfirmed?: boolean }> {
		let operationId: string | undefined;
		let startRefusal: unknown;
		try {
			const started = await apiClient.POST(startPath, { params: { path: { name } }, body: { account } });
			operationId = started.data?.id;
			if (!operationId) startRefusal = started.error ?? {};
			signal.throwIfAborted();
			if (!started.data || !operationId) return { result: failedResult(started.error) };
			const params = { path: { name, operationId } };
			let operation: Operation = started.data;
			if (operation.status === "running") setActive({ name, operation });
			while (operation.status === "running") {
				const polled = await apiClient.GET(operationPath, { params, signal });
				signal.throwIfAborted();
				if (!polled.data) {
					if (apiErrorCode(polled.error)?.startsWith("WORKER_HOST_")) return { result: failedResult(polled.error) };
					throw new AoError("SERVER_ACCOUNT_ADD_POLL_FAILED", "Could not read the server sign-in.");
				}
				operation = polled.data;
				if (operation.status === "running") {
					setActive({ name, operation });
					await waitForPoll(signal);
					signal.throwIfAborted();
				}
			}
			if (operation.status !== "succeeded" || !operation.account) return { result: { status: "failed" } };
			return { result: { status: operation.signedInAgain ? "signedInAgain" : "added" } };
		} catch {
			const result = signal.aborted ? undefined : { status: "failed" as const };
			// A refused start made no sign-in, so there is nothing to cancel.
			if (startRefusal !== undefined) return { result: failedResult(startRefusal) };
			if (!operationId) return { result, cleanupUnconfirmed: true };
			const cancelled = await apiClient.DELETE(operationPath, { params: { path: { name, operationId } } }).catch(() => undefined);
			const ended = cancelled?.data;
			if (ended && ended.status !== "running") {
				// It may have finished just before the cancel reached it.
				return { result: ended.status === "succeeded" && ended.account ? { status: ended.signedInAgain ? "signedInAgain" : "added" } : result };
			}
			// Cancel answers with the sign-in's own error once it has ended.
			const code = apiErrorCode(cancelled?.error);
			if (code?.startsWith("WORKER_HOST_") && code !== "WORKER_HOST_ACCOUNT_ADD_NOT_FOUND") return { result: failedResult(cancelled!.error) };
			return { result, cleanupUnconfirmed: true };
		}
	}

	async function run(names: string[], from: number) {
		if (running.current) return;
		const run: Run = { controller: new AbortController(), cancelRequested: false };
		const { signal } = run.controller;
		running.current = run;
		setQueue(names);
		setExpiredIndex(undefined);
		for (let i = from; i < names.length; i++) {
			const name = names[i]!;
			setActive({ name });
			const { result, cleanupUnconfirmed } = await addOnServer(name, signal);
			if (signal.aborted) {
				if (!run.cancelRequested) break;
				if (!cleanupUnconfirmed && !result) {
					onClose();
					break;
				}
				setCancelling(false);
			}
			if (result) setResults((previous) => ({ ...previous, [name]: result }));
			if (cleanupUnconfirmed) {
				setCancelUnconfirmed(true);
				break;
			}
			// Cancelled after the server had already finished: show its result, start no more.
			if (signal.aborted) break;
			if (result?.status === "expired") {
				setExpiredIndex(i);
				break;
			}
		}
		running.current = null;
		if (!signal.aborted || run.cancelRequested) setActive(undefined);
	}

	function close() {
		const run = running.current;
		if (!run) {
			onClose();
		} else if (!run.cancelRequested) {
			run.cancelRequested = true;
			setCancelling(true);
			run.controller.abort();
		}
	}

	const choosing = queue.length === 0;
	const canSkip = expiredIndex !== undefined && expiredIndex + 1 < queue.length;
	return (
		<Dialog open onOpenChange={(open) => { if (!open) close(); }}>
			<DialogContent className={settingsDialogContentClass} showCloseButton={false} onCloseAutoFocus={(event) => {
				event.preventDefault();
				trigger.focus();
			}}>
				<div className={settingsDialogHeaderClass}>
					<DialogTitle className="settings-dialog-title">{t("settings.serverAccountAdd.title", { account: label })}</DialogTitle>
					<DialogDescription className="text-sm text-muted-foreground">{t("settings.serverAccountAdd.sharedUsage")}</DialogDescription>
				</div>
				<div className={settingsDialogBodyClass}>
					{choosing ? <>
						<p className="text-control text-muted-foreground">{t("settings.serverAccountAdd.choose")}</p>
						<div className="max-h-52 divide-y divide-border overflow-y-auto">
							{hosts.map((name) => (
								<label key={name} className="flex items-center gap-3 py-2.5 text-control text-foreground">
									<Checkbox checked={selected.includes(name)} onCheckedChange={(checked) => setSelected((previous) => checked ? [...previous, name] : previous.filter((host) => host !== name))} />
									<span className="min-w-0 break-words">{name}</span>
								</label>
							))}
						</div>
					</> : <>
						<ul className="max-h-52 divide-y divide-border overflow-y-auto" aria-live="polite">
							{queue.map((name) => {
								const result = results[name];
								return (
									<li key={name} className="grid gap-1 py-2.5">
										<span className="break-words text-control font-medium text-foreground">{name}</span>
										<span className="break-words text-xs text-muted-foreground">
											{active?.name === name ? t("settings.serverAccountAdd.signingIn") : result ? resultLabel(result, t) : t("settings.serverAccountAdd.notStarted")}
										</span>
									</li>
								);
							})}
						</ul>
						{active && !cancelling ? <div className="grid gap-2">
							<p className="break-words text-control font-medium text-foreground">{t("settings.serverAccountAdd.codeFor", { name: active.name })}</p>
							<ServerSignInCode operation={active.operation} />
						</div> : null}
						{cancelling ? <p role="status" className="text-xs text-muted-foreground">{t("settings.serverAccountAdd.cancelling")}</p> : null}
						{cancelUnconfirmed ? <p role="alert" className="text-xs text-error">{t("settings.serverAccountAdd.cancelUnconfirmed")}</p> : null}
					</>}
				</div>
				<div className={settingsDialogFooterClass}>
					{choosing || active ? <Button type="button" variant="secondary" disabled={cancelling} onClick={close}>{t("confirm.cancel")}</Button> : (
						<Button type="button" variant={expiredIndex === undefined ? "primary" : "secondary"} onClick={close}>{t("common.close")}</Button>
					)}
					{choosing ? (
						<Button type="button" variant="primary" disabled={selected.length === 0} onClick={() => void run(hosts.filter((name) => selected.includes(name)), 0)}>{t("settings.serverAccountAdd.start")}</Button>
					) : active && !cancelling ? <OpenServerSignInPage loginUrl={active.operation?.loginUrl} /> : expiredIndex !== undefined ? <>
						{canSkip ? <Button type="button" variant="secondary" onClick={() => void run(queue, expiredIndex + 1)}>{t("settings.serverAccountAdd.skip")}</Button> : null}
						<Button type="button" variant="primary" onClick={() => void run(queue, expiredIndex)}>{t("settings.servers.signInRetry")}</Button>
					</> : null}
				</div>
			</DialogContent>
		</Dialog>
	);
}
