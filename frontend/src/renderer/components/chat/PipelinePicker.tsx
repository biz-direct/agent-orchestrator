import { useTranslation } from "react-i18next";
import { Check, Workflow } from "@/components/app-icons";
import { OptionMenu, OptionMenuContent, OptionMenuItem, OptionMenuTrigger } from "@/components/ui/option-menu";
import { CHAT_MENU_CLASS, TRIGGER_CLASS } from "./TurnSettingsBar";

/** The picker's value for "whatever the project is set to". */
export const PIPELINE_CHOICE_DEFAULT = "__default__";
/** The picker's value for a plain worker with no pipeline. */
export const PIPELINE_CHOICE_NORMAL = "__normal_worker__";

export type PipelineChoiceState = {
	startableWorkflows: readonly { id: string }[];
	projectDefaultWorkflow?: string;
	choice: string;
	setChoice: (choice: string) => void;
};

/**
 * Fork: which pipeline a new task starts on, shown beside the model and effort
 * controls of the new chat composer. Renders nothing when the project has no
 * startable workflow, so ordinary projects look exactly as upstream ships them.
 */
export function PipelinePicker({ pipeline, disabled }: { pipeline: PipelineChoiceState; disabled?: boolean }) {
	const { t } = useTranslation();
	if (pipeline.startableWorkflows.length === 0) return null;
	const title = t("newTask.pipeline.label");
	const defaultLabel = pipeline.projectDefaultWorkflow
		? t("newTask.pipeline.projectDefault", { workflow: pipeline.projectDefaultWorkflow })
		: t("newTask.pipeline.projectDefaultNone");
	const options = [
		{ value: PIPELINE_CHOICE_DEFAULT, label: defaultLabel },
		{ value: PIPELINE_CHOICE_NORMAL, label: t("newTask.pipeline.normalWorker") },
		...pipeline.startableWorkflows.map((workflow) => ({ value: workflow.id, label: workflow.id })),
	];
	const current = options.find((option) => option.value === pipeline.choice) ?? options[0];
	return (
		<OptionMenu>
			<OptionMenuTrigger
				variant="ghost"
				showCaret={false}
				disabled={disabled}
				aria-label={title}
				title={title}
				data-testid="new-chat-pipeline-picker"
				className={TRIGGER_CLASS}
			>
				<Workflow aria-hidden="true" className="size-icon-sm shrink-0" />
				<span className="min-w-0 max-w-[16ch] truncate">{current.label}</span>
			</OptionMenuTrigger>
			<OptionMenuContent align="start" side="top" className={CHAT_MENU_CLASS}>
				{options.map((option) => (
					<OptionMenuItem
						key={option.value}
						radio
						active={option.value === current.value}
						onSelect={() => pipeline.setChoice(option.value)}
						className="gap-2"
					>
						<span className="min-w-0 truncate text-foreground">{option.label}</span>
						{option.value === current.value ? <Check aria-hidden="true" className="ml-auto size-icon-sm shrink-0 text-foreground" /> : null}
					</OptionMenuItem>
				))}
			</OptionMenuContent>
		</OptionMenu>
	);
}
