import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { useUiStore } from "../stores/ui-store";
import type { WorkspaceSession } from "../types/workspace";
import type { MenuEntry } from "./menu-model";
import { useSessionMenuEntries } from "./SessionContextMenuItems";

const postMock = vi.hoisted(() => vi.fn());
vi.mock("../lib/api-client", async (importOriginal) => ({
	...(await importOriginal<typeof import("../lib/api-client")>()),
	apiClient: { POST: postMock },
}));
vi.mock("../hooks/useCloudGate", () => ({ useCloudGate: () => ({ cloudEnabled: false }) }));
vi.mock("../hooks/useCanResumeAgent", () => ({ useCanResumeAgent: () => false, resumeAgentOnOpen: vi.fn() }));
vi.mock("../hooks/usePinSession", () => ({ usePinSession: () => ({ mutate: vi.fn() }), useUnpinSession: () => ({ mutate: vi.fn() }) }));
vi.mock("../hooks/useEditorHandoff", () => ({
	useEditorHandoffState: () => ({ data: undefined }),
	useOpenSessionTarget: () => ({ mutate: vi.fn() }),
	editorHandoffErrorMessage: () => "",
}));
vi.mock("./SessionForkControls", () => ({ useForkSessionFromMenu: () => vi.fn(), useSessionForkOptions: () => ({ data: undefined }), useSessionForkSupported: () => true }));

const worker = {
	id: "sess-1",
	workspaceId: "proj-1",
	workspaceName: "my-app",
	title: "Fix the thing",
	provider: "claude-code",
	kind: "worker",
	status: "working",
	activity: { state: "active", lastActivityAt: "2026-12-11T10:00:00Z" },
	updatedAt: "2026-12-11T10:00:00Z",
	prs: [],
} as WorkspaceSession;

const parked = {
	...worker,
	status: "parked",
	activity: { state: "exited", lastActivityAt: "2026-12-11T10:00:00Z" },
	parked: { parkedAt: "2026-12-11T10:00:00Z", reason: "manual" },
} as WorkspaceSession;

function menu(session: WorkspaceSession) {
	const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
	const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
	return renderHook(() => useSessionMenuEntries(session), { wrapper }).result.current;
}

function item(entries: MenuEntry[], id: string) {
	const entry = entries.find((candidate) => candidate.id === id);
	return entry?.kind === "item" ? entry : undefined;
}

describe("session menu Park and Wake", () => {
	const toast = vi.fn();
	beforeEach(() => {
		postMock.mockReset().mockResolvedValue({ data: { ok: true }, error: undefined, response: { status: 200 } });
		toast.mockReset();
		useUiStore.setState({ showGlobalToast: toast });
	});

	it("offers Park for a running worker and parks it", async () => {
		const entries = menu(worker);
		expect(item(entries, "session-park")?.label).toBe("Park");
		expect(item(entries, "session-wake")).toBeUndefined();
		act(() => item(entries, "session-park")?.onSelect?.());
		await waitFor(() => expect(postMock).toHaveBeenCalledWith("/api/v1/sessions/{sessionId}/park", {
			params: { path: { sessionId: "sess-1" } },
			body: {},
		}));
		expect(toast).not.toHaveBeenCalled();
	});

	it("shows why a busy worker could not be parked", async () => {
		postMock.mockResolvedValue({
			data: undefined,
			error: { code: "SESSION_NOT_PARKABLE", message: "The session cannot be parked now: it is taking a turn", details: { reason: "working" } },
			response: { status: 409 },
		});
		const entries = menu(worker);
		act(() => item(entries, "session-park")?.onSelect?.());
		await waitFor(() => expect(toast).toHaveBeenCalledWith("Couldn't park", "It is taking a turn.", "error"));
	});

	it("offers Wake, not Park, for a parked worker", async () => {
		const entries = menu(parked);
		expect(item(entries, "session-park")).toBeUndefined();
		expect(item(entries, "session-wake")?.label).toBe("Wake");
		act(() => item(entries, "session-wake")?.onSelect?.());
		await waitFor(() => expect(postMock).toHaveBeenCalledWith("/api/v1/sessions/{sessionId}/wake", { params: { path: { sessionId: "sess-1" } } }));
	});

	it("offers a retry for a parked worker whose wake failed", () => {
		const failed = { ...parked, parked: { ...parked.parked!, wakeFailedAt: "2026-12-11T10:05:00Z" } };
		expect(item(menu(failed), "session-wake")?.label).toBe("Retry wake");
	});

	it("offers neither for an orchestrator or an exited agent", () => {
		for (const session of [{ ...worker, kind: "orchestrator" }, { ...worker, status: "exited", activity: { state: "exited", lastActivityAt: "" } }] as WorkspaceSession[]) {
			const ids = menu(session).map((entry) => entry.id);
			expect(ids).not.toContain("session-park");
			expect(ids).not.toContain("session-wake");
		}
	});
});
