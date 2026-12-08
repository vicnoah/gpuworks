import { useTranslation } from "react-i18next";
import type { BenchmarkRun } from "../../api";
import { formatTimeSec } from "../../i18n/datetime";
import { durationText } from "./evaluationUtils";
import { HelpTip } from "../../ui-kit/HelpTip";

// BenchmarkLifecycle is the run's timeline: created (and queued, if it
// conflicted), admitted, started, ended (ADR 0124). Each step shows the time
// the server recorded. A step without one is still ahead while the run is
// open, and not recorded once it has ended, rather than guessed. The wait
// between creation and admission is the one the server observed, on its
// admission clock, which the ⓘ beside it says; it is kept apart from the
// start, which also includes the executor picking the run up.
export default function BenchmarkLifecycle({ run }: { run: BenchmarkRun }) {
	const { t } = useTranslation("evaluations");
	const steps: Array<{ key: string; at?: string; extra?: string; help?: string }> = [
		{ key: "created", at: run.created_at },
		{ key: "admitted", at: run.admitted_at, extra: run.queue_wait_ms != null ? t("lifecycle.observedWait", { wait: durationText(t, run.queue_wait_ms) }) : undefined, help: t("lifecycle.observedWaitHelp") },
		{ key: "started", at: run.started_at },
		{ key: "ended", at: run.ended_at },
	];
	const title = t("lifecycle.title");
	return <section className="mt-4 border-t border-border pt-3">
		<div className="mb-2 text-fg-muted">{title}</div>
		<ol aria-label={title} className="m-0 grid list-none grid-cols-2 gap-3 p-0 sm:grid-cols-4">
			{steps.map((step) => <li key={step.key} data-step={step.key} data-recorded={step.at ? "true" : "false"} className={`border-l-2 pl-2 ${step.at ? "border-brand" : "border-border"}`}>
				<div className="text-fg-default">{t(`lifecycle.step.${step.key}`)}</div>
				<div className={step.at ? "text-fg-default" : "text-fg-muted"}>{step.at ? formatTimeSec(step.at) : run.ended ? t("lifecycle.notRecorded") : "—"}</div>
				{step.extra && <div className="flex items-center gap-1 text-fg-muted">{step.extra}{step.help && <HelpTip content={step.help} />}</div>}
			</li>)}
		</ol>
	</section>;
}
