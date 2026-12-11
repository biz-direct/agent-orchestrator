import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it } from "vitest";
import { appI18n } from "../i18n";
import type { WorkerHostState } from "../types/workspace";
import { TooltipProvider } from "./ui/tooltip";
import { WorkerHostMark, WorkerHostUnreachableGlyph } from "./WorkerHostMark";

function renderMark(state: WorkerHostState, variant?: "icon" | "label") {
	return render(
		<TooltipProvider delayDuration={0}>
			<WorkerHostMark variant={variant} workerHost={{ name: "ao-worker", state }} />
		</TooltipProvider>,
	);
}

describe("WorkerHostMark", () => {
	beforeEach(async () => {
		await appI18n.changeLanguage("en");
	});

	it.each<[WorkerHostState, string, string]>([
		["connected", "Runs on ao-worker", "text-muted-foreground"],
		["unknown", "Runs on ao-worker · checking server", "text-muted-foreground"],
		["unreachable", "ao-worker is unreachable", "text-muted-foreground"],
		["needs_sign_in", "ao-worker needs sign-in", "text-status-in-review"],
		["needs_update", "ao-worker needs an update", "text-status-in-review"],
	])("names the server and its %s state", (state, label, tone) => {
		renderMark(state);
		const mark = screen.getByRole("img", { name: label });
		expect(mark).toHaveAttribute("data-worker-host", "ao-worker");
		expect(mark).toHaveAttribute("data-worker-host-state", state);
		expect(mark).toHaveClass(tone);
		// The server icon, not the Cloud mark or the remote-host monitor.
		expect(mark.querySelector("svg")).toHaveClass("icon-server", "size-icon-sm");
	});

	it("keeps the name on hover in the icon form", async () => {
		renderMark("connected");
		expect(screen.queryByText("ao-worker")).toBeNull();
		await userEvent.hover(screen.getByRole("img", { name: "Runs on ao-worker" }));
		expect(await screen.findByRole("tooltip")).toHaveTextContent("Runs on ao-worker");
	});

	it("writes the name beside a smaller icon in the label form", () => {
		renderMark("connected", "label");
		const mark = screen.getByRole("img", { name: "Runs on ao-worker" });
		expect(mark).toHaveTextContent("ao-worker");
		expect(mark.querySelector("svg")).toHaveClass("size-icon-xs");
	});

	it.each<[WorkerHostState, string]>([
		["unreachable", "ao-worker · Unreachable"],
		["needs_sign_in", "ao-worker · Needs sign-in"],
		["needs_update", "ao-worker · Needs update"],
		["unknown", "ao-worker"],
	])("adds a %s server's state after the name in the label form", (state, text) => {
		renderMark(state, "label");
		expect(screen.getByRole("img")).toHaveTextContent(new RegExp(`^${text}$`));
	});
});

describe("WorkerHostUnreachableGlyph", () => {
	it("draws a crossed-out signal in the status slot", () => {
		const { container } = render(<WorkerHostUnreachableGlyph />);
		const glyph = container.querySelector("[data-session-unreachable]");
		expect(glyph).toHaveClass("icon-wifi-off", "size-icon-xs", "text-muted-foreground");
	});
});
