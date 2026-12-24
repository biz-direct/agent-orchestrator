import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import { type MasterChiefInboxAction, type MasterChiefInboxItem, useMasterChiefInbox, useUpdateMasterChiefInbox } from "../../hooks/useMasterChief";
import { formatRelativeTime } from "../../lib/usage-format";
import { ProjectName, SourceDrawer } from "./MasterChiefBriefing";
import { CATEGORY_KEYS, FailureNotice, reportStateKey } from "./shared";

const STATE_KEYS = {
	open: "masterchief.inbox.state.open",
	acknowledged: "masterchief.inbox.state.acknowledged",
	snoozed: "masterchief.inbox.state.snoozed",
	resolved: "masterchief.inbox.state.resolved",
} as const;

const EXPLANATION_KEYS = {
	new_blocker: "masterchief.inbox.explain.new_blocker",
	progress_reported: "masterchief.inbox.explain.progress_reported",
} as const;

const ACTION_KEYS = {
	acknowledge: "masterchief.inbox.acknowledge",
	snooze: "masterchief.inbox.snooze",
	resolve: "masterchief.inbox.resolve",
	reopen: "masterchief.inbox.reopen",
} as const;

const DAY_MS = 24 * 60 * 60 * 1000;

function actionsFor(state: MasterChiefInboxItem["effectiveState"]): MasterChiefInboxAction[] {
	switch (state) {
		case "open":
			return ["acknowledge", "snooze", "resolve"];
		case "acknowledged":
			return ["snooze", "resolve", "reopen"];
		case "snoozed":
			return ["resolve", "reopen"];
		default:
			return ["reopen"];
	}
}

export function MasterChiefInboxView({ paused }: { paused: boolean }) {
	const { t, i18n } = useTranslation();
	const inbox = useMasterChiefInbox(true);
	const update = useUpdateMasterChiefInbox();
	const page = inbox.data;
	if (inbox.isError) {
		return (
			<div className="flex flex-col items-start gap-2">
				<FailureNotice error={inbox.error} />
				<Button onClick={() => void inbox.refetch()} size="sm" type="button" variant="secondary">{t("masterchief.retry")}</Button>
			</div>
		);
	}
	if (!page) return null;
	const now = new Date();
	const idsByName = new Map<string, Set<string>>();
	for (const entry of page.items) idsByName.set(entry.projectName, (idsByName.get(entry.projectName) ?? new Set()).add(entry.projectId));
	return (
		<div className="flex flex-col gap-4">
			<div className="flex items-baseline justify-between gap-3">
				<p className="text-xs text-muted-foreground">{t("masterchief.inbox.ackNote")}</p>
				<span className="shrink-0 text-caption text-passive">{t("masterchief.observed", { when: formatRelativeTime(page.observedAt, now, i18n.language) })}</span>
			</div>
			{!page.ingested && paused ? <p role="status" className="text-sm text-foreground">{t("masterchief.inbox.paused")}</p> : null}
			{page.partial ? <p role="status" className="text-sm text-foreground">{t("masterchief.partialSnapshot")}</p> : null}
			{update.isError ? <FailureNotice error={update.error} /> : null}
			{page.items.length === 0 ? (
				<p className="text-sm text-muted-foreground">{t("masterchief.inbox.empty")}</p>
			) : (
				<ul className="flex flex-col divide-y divide-border rounded-lg bg-card">
					{page.items.map((item) => (
						<InboxRow
							disabled={paused || update.isPending}
							item={item}
							key={item.id}
							showProjectId={(idsByName.get(item.projectName)?.size ?? 0) > 1}
							onAction={(action) => update.mutate({
								id: item.id, action, expectedVersion: item.version,
								...(action === "snooze" ? { snoozeUntil: new Date(Date.now() + DAY_MS).toISOString() } : {}),
							})}
						/>
					))}
				</ul>
			)}
		</div>
	);
}

function InboxRow({ item, disabled, showProjectId, onAction }: { item: MasterChiefInboxItem; disabled: boolean; showProjectId: boolean; onAction: (action: MasterChiefInboxAction) => void }) {
	const { t, i18n } = useTranslation();
	const [open, setOpen] = useState(false);
	const now = new Date();
	const snoozeUntil = item.effectiveState === "snoozed" && item.snoozeUntil
		? new Intl.DateTimeFormat(i18n.language, { dateStyle: "medium", timeStyle: "short" }).format(new Date(item.snoozeUntil))
		: null;
	return (
		<li className="flex flex-col gap-1.5 px-3 py-2.5">
			<div className="flex items-baseline justify-between gap-3">
				<span className="min-w-0 truncate text-control font-medium text-foreground">{item.sessionName}</span>
				<span className="flex shrink-0 items-baseline gap-2 text-xs">
					<span className="text-foreground">{t(CATEGORY_KEYS[item.category])}</span>
					<span className="text-muted-foreground">{t(reportStateKey(item.reportState))}</span>
					<span className="text-muted-foreground">{snoozeUntil ? t("masterchief.inbox.snoozedUntil", { when: snoozeUntil }) : t(STATE_KEYS[item.effectiveState])}</span>
				</span>
			</div>
			<div className="flex flex-wrap items-baseline gap-x-3 gap-y-0.5 text-xs">
				<ProjectName id={item.projectId} name={item.projectName} showId={showProjectId} />
				<span className="text-muted-foreground">{item.owner ? t("masterchief.owner", { name: item.owner }) : t("masterchief.ownerUnknown")}</span>
				<span className="text-passive">{t("masterchief.inbox.age", { when: formatRelativeTime(item.firstSeenAt, now, i18n.language) })}</span>
				<span className="text-passive">{t("masterchief.inbox.updated", { when: formatRelativeTime(item.sourceAt, now, i18n.language) })}</span>
			</div>
			{item.explanation ? <p className="text-xs text-foreground">{t(EXPLANATION_KEYS[item.explanation])}</p> : null}
			<div className="flex flex-wrap items-center gap-1">
				<Button aria-expanded={open} onClick={() => setOpen((value) => !value)} size="sm" type="button" variant="ghost">
					{open ? t("masterchief.hideEvidence") : t("masterchief.showEvidence")}
				</Button>
				<span className="flex-1" />
				{actionsFor(item.effectiveState).map((action) => (
					<Button disabled={disabled} key={action} onClick={() => onAction(action)} size="sm" type="button" variant="secondary">
						{t(ACTION_KEYS[action])}
					</Button>
				))}
			</div>
			{open ? <SourceDrawer sessionId={item.sessionId} /> : null}
		</li>
	);
}
