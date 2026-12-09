import { useTranslation } from "react-i18next";
import { OptionSelect } from "../ui-kit/OptionSelect";
import { useAssistant } from "./AssistantContext";

// The mode that lets the assistant run anything it decides to; the server
// names it, and the console only styles it as the dangerous one.
const WIDEST_MODE = "auto_all";

/**
 * PermissionModeSelect is the choice of what the assistant may change on its
 * own. The modes come from the server, safest first; the choice is kept in
 * this browser and goes with every question. It renders nothing while the
 * server offers no modes.
 */
export default function PermissionModeSelect() {
  const { t } = useTranslation("ai");
  const { permissionModes, permissionMode, setPermissionMode } = useAssistant();
  if (permissionModes.length === 0 || !permissionMode) return null;
  const hint = t(`mode.${permissionMode}.hint`, { defaultValue: "" });
  const dangerous = permissionMode === WIDEST_MODE;
  return (
    <div className="mb-2 flex flex-col gap-1">
      <OptionSelect
        aria-label={t("mode.label")}
        size="sm"
        value={permissionMode}
        onChange={setPermissionMode}
        className={dangerous ? "text-fg-warning" : undefined}
        options={permissionModes.map((mode) => ({ value: mode, label: t(`mode.${mode}.label`, { defaultValue: mode }) }))}
      />
      {hint && <p className={`m-0 text-label ${dangerous ? "text-fg-warning" : "text-fg-muted"}`}>{hint}</p>}
    </div>
  );
}
