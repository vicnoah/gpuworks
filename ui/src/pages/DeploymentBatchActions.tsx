import { useState } from "react";
import { useTranslation } from "react-i18next";
import { api, type DeploymentListItem } from "../api";
import { APIError, apiErrorText } from "../apiError";
import { Badge } from "../components/ui/badge";
import { Button } from "../components/ui/button";
import { Checkbox } from "../components/ui/checkbox";
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "../components/ui/dialog";
import { Input } from "../components/ui/input";
import { RadioGroup, RadioItem } from "../components/ui/radio-group";
import { Notice } from "../ui-kit/Notice";
import { message } from "../ui-kit/feedback";
import { detailBadgeTone, effectiveDeploymentState, lifecycleOrders, stateLabel } from "./state";

export type DeploymentBatchTarget = Pick<DeploymentListItem, "id" | "name" | "served_name">;

type BatchAction = "start" | "stop" | "restart" | "delete";
type RestartStrategy = "rolling" | "all";
type SkipReason = "notOnPage" | "deleting" | "stopped" | "notStopped";

interface PlannedTarget extends DeploymentBatchTarget {
  /** The state this page shows for it; none once it has left the page. */
  state?: string;
  /** A delete interrupts its service. */
  inUse: boolean;
  skipReason?: SkipReason;
}

/** Who an order goes to, in id order, and who it skips. */
interface BatchPlan {
  sendable: PlannedTarget[];
  skipped: PlannedTarget[];
}

interface BatchItem extends DeploymentBatchTarget {
  status: "done" | "skipped" | "not_found" | "failed";
  error?: unknown;
}

interface BatchResult {
  action: BatchAction;
  items: BatchItem[];
}

const ACTIONS: BatchAction[] = ["start", "stop", "restart", "delete"];

// A deployment in one of these states serves nothing, so deleting it
// interrupts no service; the delete confirmation marks every other one.
const IDLE_STATES = new Set(["stopped", "failed", "deleting"]);

// What a batch delete asks to be typed, the same in every language.
const DELETE_WORD = "delete";

// planBatch splits the checked deployments by what this page shows for each
// now: one no longer on the page is skipped, since the scope is this page's
// rows, and so is one the drawer would not offer the order (lifecycleOrders).
// Delete goes to every deployment still on the page.
function planBatch(action: BatchAction | null, selected: DeploymentBatchTarget[], rows: DeploymentListItem[]): BatchPlan {
  const current = new Map(rows.map((row) => [row.id, row]));
  const plan: BatchPlan = { sendable: [], skipped: [] };
  for (const { id, name, served_name } of [...selected].sort((a, b) => a.id - b.id)) {
    const row = current.get(id);
    const state = row ? effectiveDeploymentState(row) : undefined;
    const target: PlannedTarget = { id, name, served_name, state, inUse: action === "delete" && state !== undefined && !IDLE_STATES.has(state) };
    const skipReason: SkipReason | undefined = !row ? "notOnPage"
      : !action || action === "delete" || lifecycleOrders(row)[action] ? undefined
      : row.desired_state === "deleting" ? "deleting" : row.desired_state === "stopped" ? "stopped" : "notStopped";
    if (skipReason) plan.skipped.push({ ...target, skipReason });
    else plan.sendable.push(target);
  }
  return plan;
}

// TargetName names a deployment by its display name and, below it, its
// served name: two deployments may share a display name, not a served name.
function TargetName({ target, strong }: { target: DeploymentBatchTarget; strong?: boolean }) {
  return <span className="flex min-w-0 flex-col">
    <span className={strong ? "font-semibold" : undefined}>{target.name || `#${target.id}`}</span>
    {target.served_name && <span className="text-label text-fg-muted">{target.served_name}</span>}
  </span>;
}

/**
 * The deployment list's batch actions on the checked rows of this page. A
 * deployment is sent an order only while it is on the page and the drawer
 * would offer it that order (planBatch); the rest are skipped, and the
 * confirmation says which and why. What the confirmation showed when it was
 * confirmed is what runs, whatever the list refreshes to meanwhile. Each
 * order is the one the drawer sends for one deployment, sent one after
 * another in id order, so the server judges every deployment as it does
 * a single one and its refusal is shown in the page's language. A
 * deployment that is gone by then counts as already gone, not as a failure.
 */
export default function DeploymentBatchActions({ selected, rows, onClear, onDone }: {
  /** The checked rows of this page. */
  selected: DeploymentBatchTarget[];
  /** This page's rows as last listed, for the state each target shows. */
  rows: DeploymentListItem[];
  onClear: () => void;
  /** Every selected deployment has been sent its order. */
  onDone: () => void;
}) {
  const { t } = useTranslation("deployments");
  const { t: tCommon } = useTranslation("common");
  const [action, setAction] = useState<BatchAction | null>(null);
  const [strategy, setStrategy] = useState<RestartStrategy>("rolling");
  const [force, setForce] = useState(false);
  const [typed, setTyped] = useState("");
  const [progress, setProgress] = useState<number | null>(null);
  const [result, setResult] = useState<BatchResult | null>(null);
  // The plan confirmed, held while it runs.
  const [running, setRunning] = useState<BatchPlan | null>(null);
  const busy = progress !== null;
  const count = selected.length;
  if (!count && !result) return null;

  const send = (kind: BatchAction, id: number): Promise<unknown> => {
    switch (kind) {
      case "start": return api.startDeployment(id);
      case "stop": return api.stopDeployment(id);
      case "restart": return api.restartDeployment(id, strategy);
      case "delete": return api.deleteDeployment(id, force);
    }
  };
  const open = (kind: BatchAction) => { setStrategy("rolling"); setForce(false); setTyped(""); setAction(kind); };
  const close = () => { if (!busy) setAction(null); };
  const summary = (items: BatchItem[]) => t("batch.summary", {
    done: items.filter((item) => item.status === "done").length,
    skipped: items.filter((item) => item.status === "skipped").length,
    notFound: items.filter((item) => item.status === "not_found").length,
    failed: items.filter((item) => item.status === "failed").length,
  });

  const { sendable, skipped } = running ?? planBatch(action, selected, rows);
  // A delete puts the ones still in use first.
  const inUse = sendable.filter((target) => target.inUse);
  const listed = [...inUse, ...sendable.filter((target) => !target.inUse)];

  const confirmed = sendable.length > 0 && (action !== "delete" || typed.trim() === DELETE_WORD);
  const run = async () => {
    if (!action || busy || !confirmed) return;
    const kind = action;
    setRunning({ sendable, skipped });
    const items: BatchItem[] = skipped.map(({ id, name, served_name }) => ({ id, name, served_name, status: "skipped" }));
    setProgress(0);
    for (const [index, { id, name, served_name }] of sendable.entries()) {
      const target = { id, name, served_name };
      try {
        await send(kind, target.id);
        items.push({ ...target, status: "done" });
      } catch (error) {
        if (error instanceof APIError && error.status === 401 && error.code === "AUTHENTICATION_REQUIRED") {
          for (const { id, name, served_name } of sendable.slice(index)) {
            items.push({ id, name, served_name, status: "failed", error });
          }
          break;
        }
        items.push({ ...target, status: error instanceof APIError && error.status === 404 ? "not_found" : "failed", error });
      }
      setProgress(items.length - skipped.length);
    }
    items.sort((a, b) => a.id - b.id);
    setRunning(null);
    setProgress(null);
    setAction(null);
    onDone();
    if (items.some((item) => item.status === "failed")) setResult({ action: kind, items });
    else message.success(summary(items));
  };

  const failed = result?.items.filter((item) => item.status === "failed") ?? [];
  const danger = action === "delete" || action === "stop" || (action === "restart" && strategy === "all");
  // Restart and delete say what the drawer says for one deployment.
  const description = action === "restart" ? t(strategy === "rolling" ? "detail.restart.rollingDescription" : "detail.restart.confirmDescription")
    : action === "delete" ? t("delete.description")
    : action === "stop" ? t("batch.stop.body") : "";

  return <>
    {count > 0 && <div className="flex flex-wrap items-center gap-2" role="group" aria-label={t("batch.aria")}>
      <span className="text-body text-fg-default">{t("batch.selected", { count })}</span>
      <Button size="sm" variant="link" onClick={onClear}>{t("batch.clear")}</Button>
      {ACTIONS.map((kind) => <Button key={kind} size="sm" variant={kind === "delete" ? "destructive" : "secondary"} onClick={() => open(kind)}>
        {t(`batch.${kind}.button`, { count })}
      </Button>)}
    </div>}
    <Dialog open={action !== null} onOpenChange={(next) => { if (!next) close(); }}>
      {action && <DialogContent closeButtonLabel={tCommon("actions.close")} closeButtonDisabled={busy} style={{ width: "min(560px, calc(100vw - 32px))" }} className="flex flex-col gap-4">
        <DialogHeader><DialogTitle>{sendable.length ? t(`batch.${action}.confirm`, { count: sendable.length }) : t("batch.none")}</DialogTitle></DialogHeader>
        {sendable.length > 0 && <>
          {action === "restart" && <RadioGroup aria-label={t("batch.restart.strategy")} value={strategy} disabled={busy}
            onValueChange={(value) => setStrategy(value as RestartStrategy)}>
            <RadioItem index={0} value="rolling" label={t("detail.restart.strategyRolling")} />
            <RadioItem index={1} value="all" label={t("detail.restart.strategyAll")} />
          </RadioGroup>}
          {description && <p className="m-0 text-body text-fg-default">{description}</p>}
          {inUse.length > 0 && <Notice tone="warning" title={t("batch.delete.inUse", { count: inUse.length })} />}
          <ul className="m-0 flex max-h-60 list-none flex-col gap-1 overflow-y-auto rounded-lg border border-border-subtle p-2" aria-label={t("batch.targets")}>
            {listed.map((target) => {
              const label = target.state ? stateLabel(target.state, tCommon) : null;
              return <li key={target.id} className="flex items-center justify-between gap-3" data-in-use={target.inUse || undefined}>
                <TargetName target={target} strong={target.inUse} />
                {label ? <Badge variant={target.inUse ? "solid" : "dot"} status={detailBadgeTone[label.status]}>{label.text}</Badge> : <span className="text-fg-muted">—</span>}
              </li>;
            })}
          </ul>
        </>}
        {skipped.length > 0 && <div className="flex flex-col gap-1.5">
          <span className="text-body text-fg-muted">{t("batch.skipped", { count: skipped.length })}</span>
          <ul className="m-0 flex max-h-40 list-none flex-col gap-1 overflow-y-auto rounded-lg border border-border-subtle p-2" aria-label={t("batch.skipped", { count: skipped.length })}>
            {skipped.map((target) => <li key={target.id} className="flex items-center justify-between gap-3 text-fg-muted">
              <TargetName target={target} />
              <span className="shrink-0">{t(`batch.skip.${target.skipReason}`)}</span>
            </li>)}
          </ul>
        </div>}
        {action === "delete" && <label className="flex items-center gap-2">
          <Checkbox checked={force} onCheckedChange={setForce} disabled={busy} />
          {t("delete.force")}
        </label>}
        {action === "delete" && force && <Notice tone="warning" title={t("delete.forceWarning")}>{t("delete.forceDescription")}</Notice>}
        {action === "delete" && <label className="flex flex-col gap-1.5">
          <span className="text-body text-fg-default">{t("batch.delete.typeToConfirm", { word: DELETE_WORD })}</span>
          <Input value={typed} placeholder={DELETE_WORD} autoComplete="off" disabled={busy}
            onChange={(event) => setTyped(event.target.value)}
            onKeyDown={(event) => { if (event.key === "Enter") void run(); }} />
        </label>}
        {busy && <p className="m-0 text-label text-fg-muted" role="status">{t("batch.progress", { done: progress, total: sendable.length })}</p>}
        <DialogFooter>
          <Button variant="secondary" disabled={busy} onClick={close}>{t("delete.cancel")}</Button>
          <Button variant={danger ? "destructive" : "primary"} loading={busy} disabled={!confirmed} onClick={() => void run()}>
            {t(action === "delete" && force ? "batch.delete.forceAction" : `batch.${action}.action`, { count: sendable.length })}
          </Button>
        </DialogFooter>
      </DialogContent>}
    </Dialog>
    {result && <Dialog open onOpenChange={(next) => { if (!next) setResult(null); }}>
      <DialogContent closeButtonLabel={tCommon("actions.close")} style={{ width: "min(640px, calc(100vw - 32px))" }} className="flex max-h-[calc(100dvh-32px)] flex-col gap-4">
        <DialogHeader><DialogTitle>{t(`batch.${result.action}.result`)}</DialogTitle></DialogHeader>
        <Notice tone="warning" title={summary(result.items)} />
        <ul className="m-0 flex min-h-0 list-none flex-col gap-3 overflow-y-auto p-0" aria-label={t("batch.failedList")}>
          {failed.map((item) => <li key={item.id} className="flex flex-col gap-1">
            <span className="font-medium text-fg-default"><TargetName target={item} /></span>
            <span className="text-fg-muted">{apiErrorText(tCommon, item.error)}</span>
          </li>)}
        </ul>
        <DialogFooter>
          <Button variant="secondary" onClick={() => setResult(null)}>{tCommon("actions.close")}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>}
  </>;
}
