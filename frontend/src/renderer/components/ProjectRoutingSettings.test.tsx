import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, expect, it, vi } from "vitest";
import { ProjectRoutingSettings } from "./ProjectRoutingSettings";
import { TooltipProvider } from "./ui/tooltip";

const { getMock, patchMock, putMock, navigateToSession } = vi.hoisted(() => ({ getMock: vi.fn(), patchMock: vi.fn(), putMock: vi.fn(), navigateToSession: vi.fn() }));
vi.mock("../lib/navigate-to-session", () => ({ useNavigateToSession: () => navigateToSession }));
vi.mock("../lib/api-client", () => ({
	apiClient: { GET: getMock, PATCH: patchMock, PUT: putMock },
	apiErrorCode: (error: { code?: string }) => error?.code,
	apiErrorMessage: (error: { message?: string }) => error?.message ?? "request failed",
}));
vi.mock("../hooks/useAgentReadinessQuery", () => ({
	useAgentReadinessQuery: () => ({ data: { agents: [
		{ id: "codex", label: "Codex", installation: { state: "installed" }, authentication: { state: "authorized" } },
		{ id: "claude-code", label: "Claude Code", installation: { state: "installed" }, authentication: { state: "authorized" } },
	] } }),
}));

const policy = (revision: string) => ({
	path: ".ao/routing.yaml", exists: true, revision,
	categories: [
		{ id: "fast", builtIn: true, description: "Bounded, low-risk work with an obvious check.", choices: [] },
		{ id: "general", builtIn: true, description: "The default for work without a clear specialist category.", choices: [{ harness: "codex", model: "gpt-6.2-sol" }] },
	],
});

const project = { id: "p", name: "Project", config: { defaultBranch: "main", smartRouting: { mode: "on" } } };

beforeEach(() => {
	putMock.mockReset().mockResolvedValue({ data: { status: "ok", project } });
	getMock.mockReset().mockImplementation(async (path: string) => {
		if (path === "/api/v1/projects/{id}") return { data: { status: "ok", project } };
		if (path === "/api/v1/projects/{id}/routing") return { data: policy("sha256:a") };
		if (path === "/api/v1/projects/{id}/routing-log") return { data: { records: [] } };
		if (path === "/api/v1/projects/{id}/routing/preview") return { data: { category: "general", categoryReason: "general_default", reason: "approved_choice", candidate: { harness: "codex", model: "gpt-6.2-sol" }, detail: "" } };
		return { data: { models: [] } };
	});
	patchMock.mockReset();
});

function renderPage() {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	return render(<QueryClientProvider client={client}><TooltipProvider><ProjectRoutingSettings projectId="p" /></TooltipProvider></QueryClientProvider>);
}

it("applies exactly the reviewed dry run", async () => {
	patchMock.mockImplementation(async (_path: string, { body }: { body: { dryRun?: boolean } }) => ({
		data: { path: ".ao/routing.yaml", applied: !body.dryRun, previousRevision: "sha256:a", revision: body.dryRun ? "sha256:a" : "sha256:b", changes: ["Changed \"general\" guidance."], diff: "+  description: Tests first\n" },
	}));
	renderPage();
	await userEvent.click(await screen.findByRole("button", { name: "Edit General" }));
	fireEvent.change(screen.getByLabelText("When to use it"), { target: { value: "Tests first" } });
	await userEvent.click(screen.getByRole("button", { name: "Review changes" }));
	expect(await screen.findByText("Changed \"general\" guidance.")).toBeInTheDocument();
	const reviewed = patchMock.mock.calls[0][1].body;
	expect(reviewed).toEqual({ action: "update", category: "general", expectedRevision: "sha256:a", description: "Tests first", choices: [{ harness: "codex", model: "gpt-6.2-sol" }], dryRun: true });
	await userEvent.click(screen.getByRole("button", { name: "Apply" }));
	await waitFor(() => expect(patchMock).toHaveBeenCalledTimes(2));
	expect(patchMock.mock.calls[1][1].body).toEqual({ ...reviewed, dryRun: undefined });
	expect(await screen.findByRole("status")).toHaveTextContent("Updated .ao/routing.yaml");
});

it("refuses a stale edit in place and rereads the policy", async () => {
	patchMock.mockResolvedValue({ error: { code: "ROUTING_POLICY_STALE", message: "routing policy changed since it was read" } });
	renderPage();
	await userEvent.click(await screen.findByRole("button", { name: "Edit General" }));
	fireEvent.change(screen.getByLabelText("When to use it"), { target: { value: "Tests first" } });
	const reads = getMock.mock.calls.filter(([path]) => path === "/api/v1/projects/{id}/routing").length;
	await userEvent.click(screen.getByRole("button", { name: "Review changes" }));
	expect(await screen.findByRole("alert")).toHaveTextContent("routing policy changed since it was read");
	await waitFor(() => expect(getMock.mock.calls.filter(([path]) => path === "/api/v1/projects/{id}/routing").length).toBeGreaterThan(reads));
});

it("keeps a built-in's custom guidance when only its choices change", async () => {
	getMock.mockImplementation(async (path: string) => {
		if (path === "/api/v1/projects/{id}") return { data: { status: "ok", project } };
		if (path === "/api/v1/projects/{id}/routing") {
			const state = policy("sha256:a");
			state.categories[1] = { ...state.categories[1], description: "Tests first" };
			return { data: state };
		}
		if (path === "/api/v1/projects/{id}/routing/preview") return { data: { reason: "project_defaults", detail: "" } };
		return { data: { models: [] } };
	});
	patchMock.mockResolvedValue({ data: { path: ".ao/routing.yaml", applied: false, previousRevision: "sha256:a", revision: "sha256:a", changes: ["Changed \"general\" choices."], diff: "" } });
	renderPage();
	await userEvent.click(await screen.findByRole("button", { name: "Edit General" }));
	expect(screen.getByLabelText("When to use it")).toHaveValue("Tests first");
	await userEvent.click(screen.getByRole("button", { name: "Remove choice (choice 1)" }));
	await userEvent.click(screen.getByRole("button", { name: "Review changes" }));
	await waitFor(() => expect(patchMock).toHaveBeenCalledOnce());
	expect(patchMock.mock.calls[0][1].body).toEqual({ action: "update", category: "general", expectedRevision: "sha256:a", choices: [], dryRun: true });
	expect(patchMock.mock.calls[0][1].body).not.toHaveProperty("description");
});

it("shows the stored mode and saves a change into the whole project config", async () => {
	renderPage();
	const mode = await screen.findByRole("button", { name: "Mode" });
	await waitFor(() => expect(mode).toHaveTextContent("On"));
	expect(screen.getByText("New workers use the routed model and effort. Manual choices still win.")).toBeInTheDocument();
	await userEvent.click(mode);
	await userEvent.click(await screen.findByRole("menuitem", { name: "Preview" }));
	await waitFor(() => expect(putMock).toHaveBeenCalledOnce());
	expect(putMock.mock.calls[0][0]).toBe("/api/v1/projects/{id}/config");
	expect(putMock.mock.calls[0][1].body).toEqual({ config: { defaultBranch: "main", smartRouting: { mode: "preview" } } });
});

it("returns to editing when Apply finds the policy changed, so the next review uses the new revision", async () => {
	patchMock.mockImplementation(async (_path: string, { body }: { body: { dryRun?: boolean } }) => body.dryRun
		? { data: { path: ".ao/routing.yaml", applied: false, previousRevision: "sha256:a", revision: "sha256:a", changes: ["Changed \"general\" guidance."], diff: "" } }
		: { error: { code: "ROUTING_POLICY_STALE", message: "routing policy changed since it was read" } });
	renderPage();
	await userEvent.click(await screen.findByRole("button", { name: "Edit General" }));
	fireEvent.change(screen.getByLabelText("When to use it"), { target: { value: "Tests first" } });
	await userEvent.click(screen.getByRole("button", { name: "Review changes" }));
	await userEvent.click(await screen.findByRole("button", { name: "Apply" }));
	expect(await screen.findByRole("alert")).toHaveTextContent("routing policy changed since it was read");
	expect(screen.getByRole("button", { name: "Review changes" })).toBeInTheDocument();
	expect(screen.getByLabelText("When to use it")).toHaveValue("Tests first");
});

// Claude Code's catalog: the "fable" alias is its default and lists no efforts;
// the catalog read folds it into the newest Fable model.
const claudeCatalog = {
	agentId: "claude-code", selectionMode: "catalog", allowCustom: true,
	models: [
		{ id: "claude-fable-5-2", label: "Fable 5.2", efforts: ["low", "medium", "high", "xhigh", "max"] },
		{ id: "claude-opus-5-5", label: "Opus 5.5", efforts: ["low", "medium", "high", "xhigh", "max"] },
		{ id: "fable", label: "Fable 5.2", isDefault: true },
	],
};

function withClaudePolicy(model: string) {
	const routed = getMock.getMockImplementation();
	getMock.mockImplementation(async (path: string, init?: { params?: { path?: Record<string, string> } }) => {
		if (path === "/api/v1/projects/{id}/routing") {
			const read = policy("sha256:a");
			return { data: { ...read, categories: read.categories.map((category) => category.id === "general" ? { ...category, choices: [{ harness: "claude-code", model }] } : category) } };
		}
		if (path === "/api/v1/agents/{agent}/models" && init?.params?.path?.agent === "claude-code") return { data: claudeCatalog };
		return routed?.(path, init);
	});
}

async function effortOptions() {
	await userEvent.click(screen.getByRole("button", { name: "Effort (choice 1)" }));
	const options = (await screen.findAllByRole("menuitem")).map((item) => item.textContent);
	await userEvent.keyboard("{Escape}");
	return options;
}

it("offers a Claude model's efforts when the picked model is the catalog's default", async () => {
	withClaudePolicy("claude-opus-5-5");
	patchMock.mockResolvedValue({ data: { path: ".ao/routing.yaml", applied: false, previousRevision: "sha256:a", revision: "sha256:a", changes: ["Changed"], diff: "" } });
	renderPage();
	await userEvent.click(await screen.findByRole("button", { name: "Edit General" }));
	await waitFor(() => expect(screen.getByRole("button", { name: "Model (choice 1)" })).toHaveTextContent("Opus 5.5"));
	await userEvent.click(screen.getByRole("button", { name: "Model (choice 1)" }));
	await userEvent.click(await screen.findByRole("menuitem", { name: /Fable 5\.2/ }));
	expect(screen.getByRole("button", { name: "Model (choice 1)" })).toHaveTextContent("Fable 5.2");
	expect(await effortOptions()).toEqual(expect.arrayContaining(["Model default", "High", "Max"]));
	await userEvent.click(screen.getByRole("button", { name: "Effort (choice 1)" }));
	await userEvent.click(await screen.findByRole("menuitem", { name: "High" }));
	await userEvent.click(screen.getByRole("button", { name: "Review changes" }));
	await waitFor(() => expect(patchMock).toHaveBeenCalled());
	expect(patchMock.mock.calls[0][1].body.choices).toEqual([{ harness: "claude-code", model: "claude-fable-5-2", effort: "high" }]);
});

const dryRun = { data: { path: ".ao/routing.yaml", applied: false, previousRevision: "sha256:a", revision: "sha256:a", changes: ["Changed"], diff: "" } };

async function reviewedChoices() {
	await userEvent.click(screen.getByRole("button", { name: "Review changes" }));
	await waitFor(() => expect(patchMock).toHaveBeenCalled());
	return patchMock.mock.calls[0][1].body.choices;
}

it("saves a saved Claude alias as its family's newest model, which the router can match", async () => {
	withClaudePolicy("opus");
	patchMock.mockResolvedValue(dryRun);
	renderPage();
	await userEvent.click(await screen.findByRole("button", { name: "Edit General" }));
	await waitFor(() => expect(screen.getByRole("button", { name: "Model (choice 1)" })).toHaveTextContent("Opus 5.5"));
	expect(await effortOptions()).toEqual(expect.arrayContaining(["Model default", "Low", "Max"]));
	expect(await reviewedChoices()).toEqual([{ harness: "claude-code", model: "claude-opus-5-5" }]);
});

it("names Claude's default model, with its efforts, when a choice switches to Claude Code", async () => {
	withClaudePolicy("claude-opus-5-5");
	const read = getMock.getMockImplementation();
	getMock.mockImplementation(async (path: string, init?: { params?: { path?: Record<string, string> } }) => path === "/api/v1/projects/{id}/routing"
		? { data: policy("sha256:a") }
		: read?.(path, init));
	patchMock.mockResolvedValue(dryRun);
	renderPage();
	await userEvent.click(await screen.findByRole("button", { name: "Edit General" }));
	await userEvent.click(screen.getByRole("button", { name: "Agent (choice 1)" }));
	await userEvent.click(await screen.findByRole("menuitem", { name: "Claude Code" }));
	await waitFor(() => expect(screen.getByRole("button", { name: "Model (choice 1)" })).toHaveTextContent("Fable 5.2"));
	expect(await effortOptions()).toEqual(expect.arrayContaining(["Model default", "High", "Max"]));
	await userEvent.click(screen.getByRole("button", { name: "Effort (choice 1)" }));
	await userEvent.click(await screen.findByRole("menuitem", { name: "High" }));
	expect(await reviewedChoices()).toEqual([{ harness: "claude-code", model: "claude-fable-5-2", effort: "high" }]);
});

it("names the agent's default model in an added choice", async () => {
	const read = getMock.getMockImplementation();
	getMock.mockImplementation(async (path: string, init?: { params?: { path?: Record<string, string> } }) => path === "/api/v1/agents/{agent}/models" && init?.params?.path?.agent === "codex"
		? { data: { agentId: "codex", selectionMode: "catalog", models: [{ id: "gpt-6.2-sol", label: "GPT 6.2 Sol", isDefault: true, efforts: ["low", "high"] }, { id: "gpt-6.3", label: "GPT 6.3", efforts: ["low"] }] } }
		: read?.(path, init));
	patchMock.mockResolvedValue(dryRun);
	renderPage();
	await userEvent.click(await screen.findByRole("button", { name: "Edit General" }));
	await userEvent.click(screen.getByRole("button", { name: "Add choice" }));
	await waitFor(() => expect(screen.getByRole("button", { name: "Model (choice 2)" })).toHaveTextContent("GPT 6.2 Sol"));
	expect(await reviewedChoices()).toEqual([{ harness: "codex", model: "gpt-6.2-sol" }, { harness: "codex", model: "gpt-6.2-sol" }]);
});

it("keeps a saved Claude context variant such as opus[1m] when only the guidance changes", async () => {
	withClaudePolicy("opus[1m]");
	patchMock.mockResolvedValue(dryRun);
	renderPage();
	await userEvent.click(await screen.findByRole("button", { name: "Edit General" }));
	await waitFor(() => expect(getMock).toHaveBeenCalledWith("/api/v1/agents/{agent}/models", expect.objectContaining({ params: expect.objectContaining({ path: { agent: "claude-code" } }) })));
	fireEvent.change(screen.getByLabelText("When to use it"), { target: { value: "Tests first" } });
	expect(await reviewedChoices()).toEqual([{ harness: "claude-code", model: "opus[1m]" }]);
});

it("lists the preview pick and loads the exact prompt only when the record is expanded", async () => {
	const fallback = getMock.getMockImplementation();
	const record = {
		id: 12, projectId: "p", sessionId: "p-12", at: "2026-12-17T14:00:00Z", source: "ui",
		taskName: "Audit account choice", mode: "preview", category: "general", categorySource: "explicit",
		detail: "Picked the highest weight.", chosen: { harness: "codex", model: "sol" },
		candidates: [{ harness: "codex", model: "sol", weight: 0.51, freshness: "fresh", windows: [
			{ id: "weekly", label: "Weekly", usedPercent: 49, freshness: "fresh" },
		] }],
	};
	const prompt = "Raw worker prompt\n  including indentation.";
	const detail = "/api/v1/projects/{id}/routing-log/{decisionId}";
	getMock.mockImplementation(async (path: string, ...args: unknown[]) => {
		if (path === "/api/v1/projects/{id}/routing-log") return { data: { records: [record] } };
		if (path === detail) return { data: { ...record, prompt } };
		return fallback?.(path, ...args);
	});
	renderPage();
	const row = await screen.findByRole("button", { name: /Audit account choice.*Preview: would choose Codex · sol.*49% used/ });
	expect(row).toHaveAttribute("aria-expanded", "false");
	expect(getMock.mock.calls.some(([path]) => path === detail)).toBe(false);
	await userEvent.click(row);
	expect(row).toHaveAttribute("aria-expanded", "true");
	expect((await screen.findByLabelText("Task prompt")).textContent).toBe(prompt);
	expect(screen.getByText(/Weight 0.510/)).toBeInTheDocument();
	expect(screen.getByRole("button", { name: "Copy prompt" })).toBeEnabled();
	await userEvent.click(screen.getByRole("link", { name: "Open session" }));
	expect(navigateToSession).toHaveBeenCalledWith("p", "p-12");
	await userEvent.click(row);
	expect(screen.queryByLabelText("Task prompt")).not.toBeInTheDocument();
});
