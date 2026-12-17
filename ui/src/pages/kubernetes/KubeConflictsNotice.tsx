import { useTranslation } from "react-i18next";
import type { KubeNodeConflict } from "../../api";
import CopyButton from "../../components/CopyButton";
import { formatTime } from "../../i18n/datetime";
import { Notice } from "../../ui-kit/Notice";

/**
 * Warning notice listing Kubernetes nodes blocked from joining this entry,
 * with per-node reason and server-supplied remediation command. Shown only
 * when the server reports active conflicts.
 */
export default function KubeConflictsNotice({ conflicts }: { conflicts?: KubeNodeConflict[] }) {
  const { t } = useTranslation("kubernetes");
  if (!conflicts || conflicts.length === 0) return null;
  const firstCommand = conflicts[0]?.remediation_command;
  const uniformCommand =
    firstCommand && conflicts.every((c) => c.remediation_command === firstCommand) ? firstCommand : undefined;
  return (
    <Notice tone="warning" title={t("conflicts.title", { count: conflicts.length })}>
      <div className="flex flex-col gap-2">
        <ul className="m-0 flex max-h-48 list-disc flex-col gap-1 overflow-y-auto ps-5 text-label">
          {conflicts.map((c) => (
            <li key={c.node_name}>
              <code className="me-1.5 font-mono text-fg-default">{c.node_name}</code>
              <span>{t(`conflicts.reason.${c.reason}`, { entry: c.conflicting_entry, defaultValue: c.reason })}</span>
              {c.reported_at && <span className="ms-1.5 text-fg-subtle">({formatTime(c.reported_at)})</span>}
              {!uniformCommand && c.remediation_command && (
                <div className="mt-1 flex items-center gap-1">
                  <code className="code-block m-0 px-2 py-0.5 text-label">{c.remediation_command}</code>
                  <CopyButton size="small" label={t("conflicts.copyUninstall")} text={c.remediation_command} />
                </div>
              )}
            </li>
          ))}
        </ul>
        <p className="m-0 text-label">{t(uniformCommand ? "conflicts.fixHost" : "conflicts.fixGeneral")}</p>
        {uniformCommand && (
          <div className="flex items-center gap-1">
            <code className="code-block m-0 px-2 py-1 text-label">{uniformCommand}</code>
            <CopyButton size="small" label={t("conflicts.copyUninstall")} text={uniformCommand} />
          </div>
        )}
      </div>
    </Notice>
  );
}
