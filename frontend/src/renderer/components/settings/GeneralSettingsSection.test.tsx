import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { Settings } from "../../hooks/useSettings";
import { useUiStore } from "../../stores/ui-store";

const { settingsMock, updateRetentionMock, updateAutoParkMock, updateCommitAttributionMock, updateSkillSharingMock, updateSuggestNextMessageMock, skillSharingError, updateArchiveOnMergeMock } = vi.hoisted(() => ({
	updateAutoParkMock: vi.fn(),
	updateSkillSharingMock: vi.fn(),
	updateSuggestNextMessageMock: vi.fn(),
	updateArchiveOnMergeMock: vi.fn(),
	skillSharingError: { current: undefined as string | undefined },
	settingsMock: vi.fn(),
	updateRetentionMock: vi.fn(),
	updateCommitAttributionMock: vi.fn(),
}));

const idle = { update: vi.fn(), saving: false, error: undefined };
vi.mock("../../hooks/useSettings", () => ({
	useSettings: () => ({ settings: settingsMock(), isLoading: false, error: null }),
	useUpdateSessionInterface: () => idle,
	useUpdateVersionRefresh: () => idle,
	useUpdateSessionRetention: () => ({ update: updateRetentionMock, saving: false, error: undefined }),
	useUpdateAutoPark: () => ({ update: updateAutoParkMock, saving: false, error: undefined }),
	useUpdateSkillSharing: () => ({ update: updateSkillSharingMock, saving: false, error: skillSharingError.current }),
	useUpdateSuggestNextMessage: () => ({ update: updateSuggestNextMessageMock, saving: false, error: undefined }),
	useUpdateCommitAttribution: () => ({ update: updateCommitAttributionMock, saving: false, error: undefined }),
	useUpdateCanvas: () => ({ update: vi.fn(), saving: false, error: undefined }),
	useUpdateArchiveOnMerge: () => ({ update: updateArchiveOnMergeMock, saving: false, error: undefined }),
}));

vi.mock("../../hooks/useEditorHandoff", () => ({
	useEditorPreference: () => ({ data: { editors: [] }, isPending: false, isError: false }),
	useSetPreferredEditor: () => ({ mutate: vi.fn(), isPending: false, isError: false }),
}));

// The real rows read the cloud gate and the CLI link; this file covers retention.
vi.mock("./DefaultCloudSandboxRow", () => ({ DefaultCloudSandboxSection: () => null }));
vi.mock("./ProfileSettingsSection", () => ({ ProfileSettingsSection: () => null }));
vi.mock("./CliLinkSettingsRow", () => ({ CliLinkSettings: () => null }));

import { GeneralSettingsSection } from "./GeneralSettingsSection";
import { TooltipProvider } from "../ui/tooltip";

function renderSection() {
	render(
		<QueryClientProvider client={new QueryClient()}>
			<TooltipProvider>
				<GeneralSettingsSection />
			</TooltipProvider>
		</QueryClientProvider>,
	);
}

function settings(overrides: Partial<Settings>): Settings {
	return {
		defaultSessionMode: "tui",
		harnessDefaults: {},
		chatHarnesses: [],
		client: "",
		localEnabled: true,
		cloudEnabled: false,
		cloudControlPlaneUrl: "",
		trackerIntakeEnabled: false,
		globalOrchestratorRules: "",
		globalWorkerRules: "",
		...overrides,
	};
}

beforeEach(() => {
	settingsMock.mockReset();
	updateRetentionMock.mockReset();
});

describe("archived session retention", () => {
	it("saves the chosen number of days", async () => {
		settingsMock.mockReturnValue(settings({ sessionRetentionDays: 0 }));
		renderSection();

		const menu = screen.getByRole("button", { name: "Delete archived sessions" });
		expect(menu).toHaveTextContent("Never");
		await userEvent.click(menu);
		await userEvent.click(await screen.findByRole("menuitem", { name: "After 30 days" }));

		expect(updateRetentionMock).toHaveBeenCalledWith(30);
	});

	it("shows a value set outside the menu as itself", () => {
		settingsMock.mockReturnValue(settings({ sessionRetentionDays: 14 }));
		renderSection();

		expect(screen.getByRole("button", { name: "Delete archived sessions" })).toHaveTextContent("After 14 days");
	});

	it("hides the control on a daemon that cannot apply it", () => {
		settingsMock.mockReturnValue(settings({}));
		renderSection();

		expect(screen.queryByRole("button", { name: "Delete archived sessions" })).not.toBeInTheDocument();
	});
});

describe("automatic parking", () => {
	beforeEach(() => updateAutoParkMock.mockReset());

	it("is hidden on a daemon that predates it", () => {
		settingsMock.mockReturnValue(settings({}));
		renderSection();

		expect(screen.queryByRole("switch", { name: "Park idle workers" })).not.toBeInTheDocument();
		expect(screen.queryByRole("button", { name: "Park idle workers after" })).not.toBeInTheDocument();
	});

	it("turns it off, keeping the idle period", async () => {
		settingsMock.mockReturnValue(settings({ autoPark: true, autoParkIdleMinutes: 15 }));
		renderSection();

		const toggle = screen.getByRole("switch", { name: "Park idle workers" });
		expect(toggle).toBeChecked();
		await userEvent.click(toggle);

		expect(updateAutoParkMock).toHaveBeenCalledWith({ enabled: false, idleMinutes: 15 });
	});

	it("saves the chosen idle period", async () => {
		settingsMock.mockReturnValue(settings({ autoPark: true, autoParkIdleMinutes: 15 }));
		renderSection();

		const menu = screen.getByRole("button", { name: "Park idle workers after" });
		expect(menu).toHaveTextContent("15 minutes");
		await userEvent.click(menu);
		await userEvent.click(await screen.findByRole("menuitem", { name: "30 minutes" }));

		expect(updateAutoParkMock).toHaveBeenCalledWith({ enabled: true, idleMinutes: 30 });
	});

	it("locks the idle period while it is off", () => {
		settingsMock.mockReturnValue(settings({ autoPark: false, autoParkIdleMinutes: 45 }));
		renderSection();

		const menu = screen.getByRole("button", { name: "Park idle workers after" });
		expect(menu).toHaveTextContent("45 minutes");
		expect(menu).toBeDisabled();
	});

	it("hides the memory-pressure switch on a daemon that predates it", () => {
		settingsMock.mockReturnValue(settings({ autoPark: true, autoParkIdleMinutes: 15 }));
		renderSection();

		expect(screen.queryByRole("switch", { name: "Park workers under memory pressure" })).not.toBeInTheDocument();
	});

	it("locks the memory-pressure switch while automatic parking is off", () => {
		settingsMock.mockReturnValue(settings({ autoPark: false, autoParkIdleMinutes: 15, autoParkPressure: true }));
		renderSection();

		expect(screen.getByRole("switch", { name: "Park workers under memory pressure" })).toBeDisabled();
	});

	it("saves the memory-pressure switch alone", async () => {
		settingsMock.mockReturnValue(settings({ autoPark: true, autoParkIdleMinutes: 15, autoParkPressure: true }));
		renderSection();

		const toggle = screen.getByRole("switch", { name: "Park workers under memory pressure" });
		expect(toggle).toBeChecked();
		expect(toggle).toBeEnabled();
		await userEvent.click(toggle);

		expect(updateAutoParkMock).toHaveBeenCalledWith({ pressure: false });
	});
});

describe("Orchestrator attribution beta switch", () => {
	it("only appears in Developer Mode", () => {
		settingsMock.mockReturnValue(settings({}));
		useUiStore.setState({ developerMode: false });
		renderSection();
		expect(screen.queryByRole("switch", { name: "Orchestrator attribution (beta)" })).not.toBeInTheDocument();
	});

	it("reflects the daemon setting and saves a change to it", async () => {
		updateCommitAttributionMock.mockReset();
		settingsMock.mockReturnValue(settings({ commitAttribution: false }));
		useUiStore.setState({ developerMode: true });
		renderSection();
		const toggle = screen.getByRole("switch", { name: "Orchestrator attribution (beta)" });
		expect(toggle).not.toBeChecked();
		await userEvent.click(toggle);
		expect(updateCommitAttributionMock).toHaveBeenCalledWith(true);
	});
});

describe("Project instructions Developer Mode switch", () => {
	it("only appears in Developer Mode", () => {
		settingsMock.mockReturnValue(settings({}));
		useUiStore.setState({ developerMode: false, projectInstructions: false });
		renderSection();
		expect(screen.queryByRole("switch", { name: "Project instructions" })).not.toBeInTheDocument();
	});

	it("toggles the ui-store flag in Developer Mode", async () => {
		settingsMock.mockReturnValue(settings({}));
		useUiStore.setState({ developerMode: true, projectInstructions: false });
		renderSection();
		const toggle = screen.getByRole("switch", { name: "Project instructions" });
		expect(toggle).not.toBeChecked();
		await userEvent.click(toggle);
		expect(useUiStore.getState().projectInstructions).toBe(true);
		useUiStore.setState({ developerMode: false, projectInstructions: false });
	});
});

describe("Share skills between agents switch", () => {
	const name = "Share skills between agents";

	it("is hidden on a daemon that predates the setting", () => {
		settingsMock.mockReturnValue(settings({}));
		renderSection();
		expect(screen.queryByRole("switch", { name })).not.toBeInTheDocument();
	});

	it("reflects the daemon setting and saves a change to it", async () => {
		updateSkillSharingMock.mockReset();
		settingsMock.mockReturnValue(settings({ skillSharing: false }));
		useUiStore.setState({ developerMode: false });
		renderSection();
		const toggle = screen.getByRole("switch", { name });
		expect(toggle).not.toBeChecked();
		await userEvent.click(toggle);
		expect(updateSkillSharingMock).toHaveBeenCalledWith(true);
	});

	it("says when the change could not be saved", () => {
		settingsMock.mockReturnValue(settings({ skillSharing: true }));
		skillSharingError.current = "daemon unavailable";
		renderSection();
		expect(screen.getByRole("switch", { name })).toBeChecked();
		expect(screen.getByRole("alert")).toHaveTextContent("Couldn't save. Try again.");
		skillSharingError.current = undefined;
	});
});

describe("Suggest next message switch (fork)", () => {
	const name = "Suggest next message";

	it("is hidden on a daemon that predates the setting", () => {
		settingsMock.mockReturnValue(settings({}));
		renderSection();
		expect(screen.queryByRole("switch", { name })).not.toBeInTheDocument();
	});

	it("is off by default and saves a change to it", async () => {
		updateSuggestNextMessageMock.mockReset();
		settingsMock.mockReturnValue(settings({ suggestNextMessage: false }));
		renderSection();
		const toggle = screen.getByRole("switch", { name });
		expect(toggle).not.toBeChecked();
		await userEvent.click(toggle);
		expect(updateSuggestNextMessageMock).toHaveBeenCalledWith(true);
	});
});

describe("Archive on merge switch", () => {
	const name = "Archive on merge";

	it("is hidden on a daemon that predates the setting", () => {
		settingsMock.mockReturnValue(settings({}));
		renderSection();
		expect(screen.queryByRole("switch", { name })).not.toBeInTheDocument();
	});

	it("reflects the daemon setting and saves a change to it", async () => {
		updateArchiveOnMergeMock.mockReset();
		settingsMock.mockReturnValue(settings({ archiveOnMerge: true }));
		renderSection();
		const toggle = screen.getByRole("switch", { name });
		expect(toggle).toBeChecked();
		await userEvent.click(toggle);
		expect(updateArchiveOnMergeMock).toHaveBeenCalledWith(false);
	});
});
