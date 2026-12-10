import { render, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { PromptRuleSources, rulesFileSourceState } from "./PromptRuleSources";

describe("rulesFileSourceState", () => {
	const read = { path: "rules.md", previewPath: "rules.md", content: "Be brief." };
	it("is in use only when this path was read and has text", () => {
		expect(rulesFileSourceState(read)).toBe("inUse");
	});
	it("is loading until the read of this path returns", () => {
		expect(rulesFileSourceState({ ...read, content: undefined })).toBe("loading");
		// The read on screen is still the previous path's.
		expect(rulesFileSourceState({ ...read, previewPath: "old.md" })).toBe("loading");
	});
	it("is empty when the file has no text, as the prompt leaves it out", () => {
		expect(rulesFileSourceState({ ...read, content: "" })).toBe("empty");
		expect(rulesFileSourceState({ ...read, content: " \n\t" })).toBe("empty");
	});
	it("reports a problem before anything else, and not set without a path", () => {
		expect(rulesFileSourceState({ ...read, problem: "not found" })).toBe("fileProblem");
		expect(rulesFileSourceState({ ...read, path: "", previewPath: "" })).toBe("notSet");
	});
});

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

	it("says an empty rules file is not used", () => {
		render(<PromptRuleSources role="worker" global="notSet" inline="notSet" file="empty" filePath="rules.md" />);
		expect(screen.getAllByRole("listitem")[2]).toHaveTextContent("File is empty, not used");
	});
});
