import { createFileRoute, useNavigate } from "@tanstack/react-router";
import { useCallback } from "react";
import { NewChatPage } from "../components/NewChatPage";
import { useMasterChiefLanding } from "../hooks/useMasterChief";
import { useUiStore } from "../stores/ui-store";
import { STANDALONE_WORKSPACE_ID } from "../types/workspace";
import { validateNewChatSearch } from "./_shell.new";

// Home is the New session page with the recent orchestrators under its composer.
export const Route = createFileRoute("/_shell/")({
	validateSearch: validateNewChatSearch,
	component: HomeRoute,
});

function HomeRoute() {
	const { project, host, report } = Route.useSearch();
	const pageKey = useUiStore((state) => state.newChatPageKey);
	const navigate = useNavigate();
	useMasterChiefLanding(useCallback(() => void navigate({ to: "/masterchief" }), [navigate]));
	return <NewChatPage key={`home:${host ?? "local"}:${pageKey}`} home projectId={project ?? STANDALONE_WORKSPACE_ID} hostId={host} report={report} />;
}
