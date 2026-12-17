import { useEffect, useRef, useState } from "react";
import { useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { Button } from "./ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "./ui/dialog";
import { Input } from "./ui/input";
import { FormField } from "../ui-kit/form/FormField";
import { formSubmit } from "../ui-kit/form/submit";
import { Notice } from "../ui-kit/Notice";
import { api, type AuthUser } from "../api";
import { APIError, apiErrorText } from "../apiError";

type Values = { displayName: string };

/**
 * DisplayNameModal sets the signed-in account's own display name. The server
 * trims and judges the value and says whether the account may set it at all;
 * onSaved gets its answer, the account as /auth/me reads it. When the server
 * says the account may not (it was linked to an identity source meanwhile),
 * onStale lets the caller read the account again.
 */
export default function DisplayNameModal({ open, current, onClose, onSaved, onStale }: {
  open: boolean;
  current: string;
  onClose: () => void;
  onSaved: (user: AuthUser) => void;
  onStale: () => void;
}) {
  const { t } = useTranslation("auth");
  const { t: tCommon } = useTranslation("common");
  const formRef = useRef<HTMLFormElement>(null);
  const form = useForm<Values>({ shouldFocusError: false, defaultValues: { displayName: current } });
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    if (open) form.reset({ displayName: current });
  }, [open, current, form]);

  const close = () => {
    if (saving) return;
    setError("");
    onClose();
  };

  async function submit(values: Values) {
    setSaving(true);
    setError("");
    try {
      onSaved(await api.setDisplayName(values.displayName));
    } catch (err) {
      if (err instanceof APIError && err.code === "DISPLAY_NAME_INVALID") {
        form.setError("displayName", { message: apiErrorText(tCommon, err) });
      } else {
        setError(apiErrorText(tCommon, err));
        if (err instanceof APIError && err.code === "DISPLAY_NAME_SET_BY_IDENTITY_SOURCE") onStale();
      }
    } finally {
      setSaving(false);
    }
  }

  return (
    <Dialog open={open} onOpenChange={(next) => { if (!next) close(); }} disablePointerDismissal>
      <DialogContent closeButtonLabel={tCommon("actions.close")} closeButtonDisabled={saving} style={{ width: "min(440px, calc(100vw - 32px))", maxWidth: "calc(100vw - 32px)" }}>
        <DialogHeader>
          <DialogTitle>{t("displayName.title")}</DialogTitle>
          <DialogDescription>{t("displayName.description")}</DialogDescription>
        </DialogHeader>
        <form ref={formRef} noValidate onSubmit={formSubmit(form, () => formRef.current, submit)} className="flex flex-col gap-4">
          {error && <Notice tone="danger" title={error} />}
          <FormField control={form.control} name="displayName" label={t("displayName.label")} description={t("displayName.hint")}>
            {(binding) => <Input {...binding} autoComplete="name" disabled={saving}
              onChange={(event) => { binding.onChange(event); setError(""); }} />}
          </FormField>
          <DialogFooter>
            <Button variant="ghost" onClick={close} disabled={saving}>{tCommon("actions.cancel")}</Button>
            <Button type="submit" variant="primary" loading={saving}>{t("displayName.submit")}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
