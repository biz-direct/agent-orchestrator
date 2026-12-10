import { InspectorSection as Section } from "@aoagents/product-ui";
import { useTranslation } from "react-i18next";
import { useSessionUsageSummaries } from "../hooks/useSessionUsageSummaries";
import { formatEstimatedCost } from "../lib/format-cost";
import { formatTokens } from "../lib/usage-format";
import type { WorkspaceSession } from "../types/workspace";

/**
 * Fork: this session's estimated cost and tokens in the inspector. Upstream
 * moved spend to the Usage page (#6641); the fork keeps a per-session figure
 * where the session is being watched. Reads the same per-session summaries
 * the Usage page and the memory report use, and renders nothing until the
 * session has usage to show.
 */
export function SessionUsageSection({ hostId, session }: { hostId?: string; session: WorkspaceSession }) {
	// Cloud sessions are metered by the control plane, not by this daemon. The
	// usage hook has no off switch (no project means every project), so the
	// read lives in a child that only local sessions mount.
	if (session.cloud) return null;
	return <LocalSessionUsage hostId={hostId} session={session} />;
}

function LocalSessionUsage({ hostId, session }: { hostId?: string; session: WorkspaceSession }) {
	const { t, i18n } = useTranslation();
	const usage = useSessionUsageSummaries(session.workspaceId, hostId).data?.get(session.id);
	if (!usage) return null;
	const cost = formatEstimatedCost(usage.estimatedCost);
	const tokens = usage.processedTokens;
	if (cost === null && (tokens === null || tokens === 0)) return null;
	return (
		<Section title={t("inspector.usage.title")}>
			<dl className="grid grid-cols-[1fr_auto] gap-x-3 gap-y-1 text-xs leading-normal" data-testid="session-usage">
				<dt className="text-settings-muted">{t("inspector.usage.estimatedCost")}</dt>
				<dd className="text-right tabular-nums text-foreground" data-testid="session-usage-cost">
					{cost ?? t("inspector.usage.metricUnavailable", { label: t("inspector.usage.cost") })}
				</dd>
				<dt className="text-settings-muted">{t("inspector.usage.processedTokens")}</dt>
				<dd
					className="text-right tabular-nums text-foreground"
					data-testid="session-usage-tokens"
					title={tokens === null ? undefined : t("inspector.usage.tokensExact", { count: tokens })}
				>
					{tokens === null ? t("inspector.usage.processedTokensUnavailable") : formatTokens(tokens, i18n.language)}
				</dd>
			</dl>
			{usage.incomplete || usage.estimatedCost?.coverage === "partial" ? (
				<p className="mt-1.5 text-pretty text-caption leading-normal text-settings-muted" role="note">
					{t("inspector.usage.incomplete")}
				</p>
			) : null}
		</Section>
	);
}
