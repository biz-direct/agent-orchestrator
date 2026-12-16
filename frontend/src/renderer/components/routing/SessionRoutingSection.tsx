import { InspectorSection as Section } from "@aoagents/product-ui";
import { useTranslation } from "react-i18next";
import { agentLabel } from "../../lib/agent-options";
import type { WorkspaceSession } from "../../types/workspace";
import { RouteExplanation } from "./RouteExplanation";

/**
 * Why this worker runs the model it does: the Smart Routing decision recorded
 * at launch. A worker started without routing renders nothing.
 */
export function SessionRoutingSection({ session }: { session: WorkspaceSession }) {
	const { t } = useTranslation();
	const decision = session.routingDecision;
	if (!decision) return null;
	return (
		<Section title={t("inspector.routing.title")}>
			<RouteExplanation decision={decision} agentLabel={agentLabel} />
		</Section>
	);
}
