import { render, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { PromptRuleSources } from "./PromptRuleSources";

describe("PromptRuleSources", () => {
	it("lists the sources in the order they apply: global, project instructions, rules file", () => {
		render(<PromptRuleSources role="worker" global="inUse" inline="inUse" file="inUse" filePath="docs/worker-rules.md" />);
		const list = within(screen.getByTestId("prompt-rule-sources-worker"));
		const rows = list.getAllByRole("listitem");
		expect(rows.map((row) => row.getAttribute("data-source"))).toEqual(["global", "inline", "file"]);
		expect(rows[0]).toHaveTextContent("1. Global rules");
		expect(rows[1]).toHaveTextContent("2. Project instructions");
		expect(rows[2]).toHaveTextContent("3. Project rules file");
		expect(rows[2]).toHaveTextContent("docs/worker-rules.md");
	});

	it("says who can change each source", () => {
		render(<PromptRuleSources role="orchestrator" global="inUse" inline="notSet" file="notSet" />);
		expect(screen.getByText(/Agents cannot change them/)).toBeInTheDocument();
		expect(screen.getByText(/same text as Project settings, Instructions/)).toBeInTheDocument();
	});

	it("shows each source's state", () => {
		render(<PromptRuleSources role="orchestrator" global="skipped" inline="notSet" file="fileProblem" filePath="missing.md" />);
		const rows = screen.getAllByRole("listitem");
		expect(rows[0]).toHaveTextContent("Skipped for this project");
		expect(rows[1]).toHaveTextContent("Not set");
		expect(rows[2]).toHaveTextContent("Cannot be read");
		expect(rows.map((row) => row.getAttribute("data-state"))).toEqual(["skipped", "notSet", "fileProblem"]);
	});
});
