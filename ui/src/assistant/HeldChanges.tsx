import { useId } from "react";
import { useTranslation } from "react-i18next";
import { Badge } from "../components/ui/badge";
import { Button } from "../components/ui/button";
import type { AIHeldAction } from "../api";
import { useAssistant, type Turn } from "./AssistantContext";

const effectStatus = { read: "neutral", recoverable: "info", irreversible: "danger" } as const;

/**
 * HeldChanges is the card under an answer that proposed changes: each one's
 * method and path, how far it can be undone, why, and its body. None of them
 * has run; "Run these changes" sends exactly these back as a confirmation,
 * "Dismiss" leaves them. What the user did is kept with the turn.
 */
export default function HeldChanges({ turn, last }: { turn: Turn; last: boolean }) {
  const { t } = useTranslation("ai");
  const { turns, permissionMode, confirmChanges, dismissChanges } = useAssistant();
  const hintID = useId();
  if (turn.answer.status !== "done" || turn.answer.live.held.length === 0) return null;
  const held = turn.answer.live.held;
  const state = turn.heldState;
  const readOnly = permissionMode === "read_only";
  const busy = turns.some((x) => x.answer.status === "streaming");
  // Only the answer a thread ends on can be confirmed: the server takes the
  // changes from the thread's last answer.
  const superseded = !state && !last;
  const canRun = !state && last && !readOnly && !busy;
  const irreversible = held.some((h) => h.effect === "irreversible");
  const hint = state === "confirmed" ? t("change.confirmed")
    : state === "dismissed" ? t("change.dismissed")
      : superseded ? t("change.superseded")
        : readOnly ? t("change.readOnly") : "";
  const title = t("change.title", { count: held.length });
  return (
    <section aria-label={title} className="flex w-full flex-col gap-2 rounded-md border border-border bg-surface-raised p-3">
      <h4 className="m-0 text-sm font-semibold text-fg-default">{title}</h4>
      <p className="m-0 text-label text-fg-muted">{t("change.notRun")}</p>
      <ul aria-label={title} className="m-0 flex list-none flex-col gap-2 p-0">
        {held.map((h) => <ChangeRow key={h.id} change={h} />)}
      </ul>
      <div className="flex flex-wrap items-center gap-2">
        <Button variant={irreversible ? "destructive" : "primary"} size="sm" disabled={!canRun} aria-describedby={hint ? hintID : undefined} onClick={() => confirmChanges(turn.id)}>
          {t("change.run")}
        </Button>
        <Button variant="secondary" size="sm" disabled={!!state || superseded} onClick={() => dismissChanges(turn.id)}>
          {t("change.dismiss")}
        </Button>
      </div>
      {hint && <p id={hintID} role="status" className="m-0 text-label text-fg-muted">{hint}</p>}
    </section>
  );
}

function ChangeRow({ change }: { change: AIHeldAction }) {
  const { t } = useTranslation("ai");
  const hasBody = change.body !== undefined && change.body !== null;
  return (
    <li className="flex flex-col gap-1 rounded-sm border border-border-subtle px-2 py-1.5">
      <div className="flex flex-wrap items-center gap-1.5">
        <code className="min-w-0 break-all font-mono text-label">{change.method} {change.path}</code>
        <Badge size="sm" status={effectStatus[change.effect] ?? "neutral"}>{t(`change.effect.${change.effect}`, { defaultValue: change.effect })}</Badge>
      </div>
      {change.reason && <span className="text-label text-fg-muted">{change.reason}</span>}
      {hasBody && (
        <details>
          <summary className="cursor-pointer text-label text-fg-muted">{t("change.body")}</summary>
          <pre className="m-0 mt-1 whitespace-pre-wrap break-all rounded-sm bg-emphasis px-2 py-1.5 text-body">{JSON.stringify(change.body, null, 2)}</pre>
        </details>
      )}
    </li>
  );
}
