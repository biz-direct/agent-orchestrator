import { useTranslation } from "react-i18next";
import type { PromptRole } from "../../hooks/usePromptViews";

export type RuleSourceState = "inUse" | "notSet" | "skipped" | "loading" | "loadFailed" | "fileProblem" | "empty";

/**
 * The rules file's state, from the preview read of the path in the field. The
 * prompt trims the file and leaves an empty one out, so only a read of this
 * exact path that returned text counts as in use.
 */
export function rulesFileSourceState({ path, problem, previewPath, content }: {
	/** The trimmed path in the field. */
	path: string;
	/** A validation or read error for that path. */
	problem?: string | null;
	/** The path the preview read is for; it trails the field while typing. */
	previewPath: string;
	/** What the read returned; undefined until it has. */
	content: string | undefined;
}): RuleSourceState {
	if (!path) return "notSet";
	if (problem) return "fileProblem";
	if (previewPath !== path || content === undefined) return "loading";
	return content.trim() === "" ? "empty" : "inUse";
}

/**
 * Fork: where a role's standing rules come from, in the order they are added
 * to the prompt: the host's global rules, then the project's instructions
 * (upstream #9912, the same text as Project settings > Instructions), then the
 * project's rules file (upstream #7448). Read-only; the fields below edit them.
 */
export function PromptRuleSources({ role, global, inline, file, filePath }: {
	role: PromptRole;
	global: RuleSourceState;
	inline: RuleSourceState;
	file: RuleSourceState;
	/** The rules file path, shown when one is set. */
	filePath?: string;
}) {
	const { t } = useTranslation();
	const rows: Array<{ id: string; name: string; state: RuleSourceState; detail?: string; note?: string }> = [
		{ id: "global", name: t("settings.prompts.sources.global"), state: global, note: t("settings.prompts.sources.globalNote") },
		{ id: "inline", name: t("settings.prompts.sources.inline"), state: inline, note: t("settings.prompts.sources.inlineNote") },
		{ id: "file", name: t("settings.prompts.sources.file"), state: file, detail: filePath || undefined },
	];
	return (
		<section className="flex flex-col gap-1.5" aria-label={t("settings.prompts.sources.title")} data-testid={`prompt-rule-sources-${role}`}>
			<p className="text-xs font-medium text-foreground">{t("settings.prompts.sources.title")}</p>
			<ol className="flex flex-col gap-1.5">
				{rows.map((row, index) => (
					<li key={row.id} className="flex flex-col gap-0.5 text-xs leading-normal" data-source={row.id} data-state={row.state}>
						<div className="flex items-baseline justify-between gap-3">
							<span className="min-w-0 text-foreground">
								<span className="tabular-nums text-muted-foreground">{index + 1}. </span>
								{row.name}
								{row.detail ? <span className="ml-1.5 break-all font-mono text-muted-foreground">{row.detail}</span> : null}
							</span>
							<span className={row.state === "loadFailed" || row.state === "fileProblem" ? "shrink-0 text-destructive" : "shrink-0 text-muted-foreground"}>
								{t(`settings.prompts.sources.state.${row.state}`)}
							</span>
						</div>
						{row.note ? <p className="text-pretty text-muted-foreground">{row.note}</p> : null}
					</li>
				))}
			</ol>
		</section>
	);
}
