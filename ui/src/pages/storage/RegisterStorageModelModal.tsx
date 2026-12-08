import { useState } from "react";
import { useTranslation } from "react-i18next";
import { api } from "../../api";
import { Button } from "../../components/ui/button";
import { Checkbox } from "../../components/ui/checkbox";
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "../../components/ui/dialog";
import { Input } from "../../components/ui/input";
import { HelpTip } from "../../ui-kit/HelpTip";
import { Notice } from "../../ui-kit/Notice";
import { message } from "../../ui-kit/feedback";
import { directoryRejected, forceableRefusal, localRegistrationErrorText, modelDirFindingsText, storageImportErrorText } from "../models/localRegistrationError";

export default function RegisterStorageModelModal({ storageId, onClose, onRegistered }: {
  storageId: number;
  onClose: () => void;
  onRegistered: () => void;
}) {
  const { t } = useTranslation("models");
  const { t: tCommon } = useTranslation("common");
  const [path, setPath] = useState("");
  const [force, setForce] = useState(false);
  const [busy, setBusy] = useState(false);
  // Why the directory was refused; forcing is offered only when the server
  // says it would register the directory.
  const [problem, setProblem] = useState<{ text: string; rejected: boolean; forceable: boolean } | null>(null);
  const refuse = (text: string, refusal: unknown) => {
    const forceable = forceableRefusal(refusal);
    setProblem({ text, rejected: directoryRejected(refusal), forceable });
    if (!forceable) setForce(false);
  };
  const submit = async () => {
    setBusy(true);
    setProblem(null);
    try {
      const result = await api.importStorage(storageId, [{ rel_path: path.trim(), ...(force ? { force: true } : {}) }]);
      const failed = result.failed[0];
      if (failed) { refuse(storageImportErrorText(t, failed.error_detail, failed.error), failed.error_detail); return; }
      for (const item of result.imported) if (item.registration_findings?.length) message.warning(<span style={{ whiteSpace: "pre-wrap" }}>{`${t("register.inspectionWarning")}\n${modelDirFindingsText(t, item.registration_findings)}`}</span>, 10);
      message.success(t("register.registered"));
      onRegistered();
      onClose();
    } catch (error) {
      refuse(localRegistrationErrorText(t, error), error);
    } finally {
      setBusy(false);
    }
  };
  return <Dialog open onOpenChange={(open) => { if (!open && !busy) onClose(); }}>
    <DialogContent closeButtonLabel={tCommon("actions.close")} closeButtonDisabled={busy}>
      <form className="flex flex-col gap-3" onSubmit={(event) => { event.preventDefault(); void submit(); }}>
        <DialogHeader><DialogTitle>{t("register.manualDirectory")}</DialogTitle></DialogHeader>
        <label htmlFor="storage-model-path">{t("register.relativePath")}</label>
        <Input id="storage-model-path" value={path} disabled={busy} onChange={(event) => { setPath(event.target.value); setForce(false); setProblem(null); }} />
        {problem && <Notice tone={problem.rejected ? "warning" : "danger"} title={t(problem.rejected ? "register.inspectionWarning" : "register.failedTitle")}><div style={{ whiteSpace: "pre-wrap" }}>{problem.text}</div></Notice>}
        {problem?.forceable && <div className="flex items-center gap-1">
          <label className="flex items-center gap-2"><Checkbox checked={force} disabled={busy} onCheckedChange={setForce} />{t("register.forceDirectory")}</label>
          <HelpTip content={t("register.forceHelp")} />
        </div>}
        <DialogFooter>
          <Button type="button" variant="secondary" disabled={busy} onClick={onClose}>{t("action.cancel")}</Button>
          <Button type="submit" variant="primary" loading={busy} disabled={!path.trim()}>{t(force ? "register.forceConfirm" : "register.confirm")}</Button>
        </DialogFooter>
      </form>
    </DialogContent>
  </Dialog>;
}
