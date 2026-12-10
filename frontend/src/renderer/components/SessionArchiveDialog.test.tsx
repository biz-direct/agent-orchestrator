import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { expect, test, vi } from "vitest";
import type { WorkspaceSession } from "../types/workspace";
import { SessionArchiveDialog } from "./SessionArchiveDialog";

vi.mock("../hooks/useSettings", () => ({ useSettings: () => ({ settings: { cloudControlPlaneUrl: "https://cp.test" } }) }));

function withQueries(ui: ReactNode) {
	return <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>{ui}</QueryClientProvider>;
}

const cloudSession = {
	id: "session-1",
	workspaceId: "project-1",
	workspaceName: "Project",
	title: "Cloud worker",
	provider: "claude-code",
	status: "working",
	updatedAt: "2026-10-01T00:00:00Z",
	prs: [],
	cloud: { orgId: "org-1" },
	outputType: "artifact",
	artifactFiles: [{ kind: "html", name: "report.html", path: "report.html", size: 1, updatedAt: "2026-10-01T00:00:00Z" }],
} as WorkspaceSession;

// Fork: archiving never deletes artifacts, so the dialog offers no delete option
// and always confirms with the artifacts kept.
test.each([
	["a cloud session", cloudSession],
	["a local session with published artifacts", {
		...cloudSession,
		cloud: undefined,
		artifactFiles: [
			{ kind: "markdown", name: "a.md", path: "a.md", size: 1, updatedAt: "2026-10-01T00:00:00Z", shareUrl: "https://l/a" },
			{ kind: "markdown", name: "b.md", path: "b.md", size: 1, updatedAt: "2026-10-01T00:00:00Z" },
		],
	} as WorkspaceSession],
])("never offers to delete the artifacts of %s", async (_label, session) => {
	const onConfirm = vi.fn();
	render(withQueries(<SessionArchiveDialog open onOpenChange={vi.fn()} onConfirm={onConfirm} session={session} trigger={<span />} />));

	const dialog = screen.getByRole("dialog", { name: "Are you sure you want to archive this session?" });
	expect(within(dialog).queryByRole("checkbox")).toBeNull();
	expect(within(dialog).queryByText(/public link will stop working/)).toBeNull();
	await userEvent.click(within(dialog).getByRole("button", { name: "Confirm, archive session" }));

	expect(onConfirm).toHaveBeenCalledWith({ deleteArtifacts: false });
});
