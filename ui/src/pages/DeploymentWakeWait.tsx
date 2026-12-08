import { Alert, Button, Popconfirm, Space, Typography } from "antd";
import { useTranslation } from "react-i18next";
import { formatTime } from "../i18n/datetime";
import { durationText } from "./durationText";

// WakeRefusalState is why the last wake was refused: the server's own words,
// who holds the memory, and whether yielding is offered (params.can_yield,
// decided by the server: awake occupants are on a short card). A card held
// by a process outside the platform cannot be freed by any order of ours.
export interface WakeRefusalState {
  code: "WAKE_INSUFFICIENT_GPU_MEMORY" | "WAKE_GPU_HELD_OUTSIDE";
  text: string;
  occupants: string[];
  canYield: boolean;
}

// yieldOffered reads params.can_yield, the server's answer to whether yielding
// is offered.
export function yieldOffered(value: unknown): boolean {
  return value === true;
}

// occupantNames reads the occupants a refusal names: the server sends them as a
// list of deployment names.
export function occupantNames(value: unknown): string[] {
  if (Array.isArray(value)) return value.filter((item): item is string => typeof item === "string" && item !== "");
  return typeof value === "string" && value ? [value] : [];
}

// WakeRefusalAlert shows a refused wake. When the cards are short because
// other deployments hold them, it offers the two ways on: wait for room (the
// server wakes the sleepers once the cards are free) or, when the server says
// yielding frees them, put the occupants to sleep and then wake. Putting them
// to sleep is confirmed first: the occupants an operator's wake puts to sleep
// stay asleep, held, until someone wakes them by hand
// (docs/explanation/service-levels.md).
export function WakeRefusalAlert({ refusal, limitSec, busy, onWait, onYield }: {
  refusal: WakeRefusalState;
  // How long a waiting wake waits for room, as the server says.
  limitSec: number;
  busy: boolean;
  onWait: () => void;
  onYield: () => void;
}) {
  const { t } = useTranslation("deployments");
  if (refusal.code === "WAKE_GPU_HELD_OUTSIDE") {
    return <Alert type="warning" showIcon style={{ flexBasis: "100%" }} message={t("sleep.refused.heldOutside")} description={refusal.text} />;
  }
  const occupants = refusal.occupants.length > 0 ? refusal.occupants.join(", ") : t("sleep.refused.theOccupants");
  return (
    <Alert
      type="warning"
      showIcon
      style={{ flexBasis: "100%" }}
      message={t("sleep.refused.title")}
      description={
        <Space direction="vertical" size={8}>
          <Typography.Text>{refusal.text}</Typography.Text>
          <Space wrap>
            <Button size="small" loading={busy} onClick={onWait}>{t("sleep.refused.wait")}</Button>
            {refusal.canYield && <Popconfirm
              title={t("sleep.refused.yieldConfirm", { occupants })}
              description={t("sleep.refused.yieldHeld", { occupants })}
              onConfirm={onYield}
              okText={t("sleep.refused.yieldOk")}
              cancelText={t("sleep.refused.yieldCancel")}
            >
              <Button size="small" type="primary" loading={busy}>{t("sleep.refused.yield", { occupants })}</Button>
            </Popconfirm>}
          </Space>
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>{t(refusal.canYield ? "sleep.refused.hint" : "sleep.refused.hintWaitOnly", { limit: durationText(t, limitSec) })}</Typography.Text>
        </Space>
      }
    />
  );
}

// WakeWaitingBanner says a wake of this deployment waits for room since when,
// and lets the operator give up waiting.
export function WakeWaitingBanner({ since, limitSec, busy, onCancel }: { since: string; limitSec: number; busy: boolean; onCancel: () => void }) {
  const { t } = useTranslation("deployments");
  return (
    <Alert
      type="info"
      showIcon
      style={{ flexBasis: "100%" }}
      message={t("sleep.waiting.since", { time: formatTime(since) })}
      description={t("sleep.waiting.hint", { limit: durationText(t, limitSec) })}
      action={<Button size="small" loading={busy} onClick={onCancel}>{t("sleep.waiting.cancel")}</Button>}
    />
  );
}
