import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Link } from "react-router-dom";
import { Button } from "../../components/ui/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "../../components/ui/dialog";
import { Notice } from "../../ui-kit/Notice";
import type { DeploymentReference } from "../../deploymentReferences";

/**
 * Says which deployments keep a node, each linked to its page. When the
 * server says every one is stopped and runs nothing, it offers to delete them
 * together with the node; the server decides that, not this dialog (GWKS-558).
 * When the refusal came after the agent was uninstalled, it says so: the node
 * stays offline, and deleting it again only removes its record (GWKS-588).
 */
export default function NodeInUseDialog({ name, deployments, deletable, agentUninstalled = false, onDeleteWith, onClose }: {
  name: string;
  deployments: DeploymentReference[];
  deletable: boolean;
  agentUninstalled?: boolean;
  onDeleteWith: () => Promise<void>;
  onClose: () => void;
}) {
  const { t } = useTranslation("nodes");
  const { t: tCommon } = useTranslation("common");
  const [busy, setBusy] = useState(false);
  const remove = async () => {
    setBusy(true);
    try { await onDeleteWith(); } finally { setBusy(false); }
  };
  return (
    <Dialog open onOpenChange={(open) => { if (!open && !busy) onClose(); }}>
      <DialogContent closeButtonLabel={tCommon("actions.close")} closeButtonDisabled={busy} style={{ width: "min(640px, calc(100vw - 32px))" }} className="flex flex-col gap-4">
        <DialogHeader><DialogTitle>{t("inUse.title", { name })}</DialogTitle></DialogHeader>
        <Notice tone={deletable && !agentUninstalled ? "info" : "warning"} title={t(deletable ? "inUse.idle" : "inUse.running", { count: deployments.length })}>
          {agentUninstalled ? t("inUse.agentUninstalled") : undefined}
        </Notice>
        <ul className="m-0 flex list-none flex-col gap-1 p-0">
          {deployments.map((d) => (
            <li key={d.id} className="flex flex-wrap items-center gap-2">
              <Link to={`/deployments?deployment=${d.id}`}>{d.name || `#${d.id}`}</Link>
              <span className="text-fg-muted">{t("inUse.row", { state: t(`inUse.state.${d.state}`, { defaultValue: d.state }), count: d.instances })}</span>
            </li>
          ))}
        </ul>
        <DialogFooter>
          <Button variant="secondary" disabled={busy} onClick={onClose}>{tCommon("actions.close")}</Button>
          {deletable && <Button variant="destructive" loading={busy} onClick={() => void remove()}>{t("inUse.deleteWith", { count: deployments.length })}</Button>}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
