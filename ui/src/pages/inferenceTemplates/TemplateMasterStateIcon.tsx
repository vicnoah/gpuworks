import { useTranslation } from "react-i18next";
import type { InferenceTemplate } from "../../api";
import { Tooltip } from "../../components/ui/tooltip";
import { ConsoleIcon } from "../../ui-kit/consoleIcons";

/**
 * Whether the registered model of a template has its files in place, as the
 * server answers it (master_state): green when in place, grey when not, and
 * nothing for a template with no registered model.
 */
export function TemplateMasterStateIcon({ state }: { state: InferenceTemplate["master_state"] }) {
  const { t } = useTranslation("inferenceTemplates");
  if (state !== "present" && state !== "absent") return null;
  const label = t(`masterState.${state}`);
  return <Tooltip content={label}>
    <span role="img" aria-label={label} tabIndex={0} data-state={state}
      className={`ml-1 inline-flex align-middle ${state === "present" ? "text-fg-success" : "text-fg-muted"}`}>
      <ConsoleIcon.storage size={14} aria-hidden="true" />
    </span>
  </Tooltip>;
}
