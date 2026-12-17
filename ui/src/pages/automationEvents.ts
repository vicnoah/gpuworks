import type { TFunction } from "i18next";

import type { InstanceEvent } from "../api";
import { durationText } from "./durationText";
import { paramList as list, paramNumber as num, paramText as text } from "./eventParams";

/**
 * The automation's timeline entries (kind "automation"): what a
 * schedule, auto sleep, a yield or a waiting wake did to the deployment. Their params
 * are lists and names, not counts, so they are worded here rather than by the
 * lifecycle mapping. The node-replacement entries are worded in
 * nodeReplacementEvents.ts.
 */
export const automationEventCodes = [
  "AUTO_SLEEP",
  "AUTO_WAKE",
  "AUTO_SCALE",
  "WAKE_WAITING",
  "WAKE_WAIT_TIMEOUT",
  "SCHEDULE_ACTION_FAILED",
  "SCHEDULE_ACTION_SKIPPED",
  "YIELDED_FOR_WAKE",
  "RESIDENCY_OVERLAP",
  "WAKE_NOT_LANDED",
] as const;

const known = new Set<string>(automationEventCodes);

export function isAutomationEvent(code: string): boolean {
  return known.has(code);
}

// shortIDs names instances by the first characters of their uuid, as the
// instance panels do.
function shortIDs(ids: string[]): string {
  return ids.map((id) => id.slice(0, 8)).join(", ");
}

// preemptCause words a deployment giving its GPUs to another under its yield
// policy: who got them, why (idle for the idle time, rank, a time-slice turn)
// and whether requests in flight were cut off.
function preemptCause(t: TFunction<"deployments">, event: InstanceEvent, name?: DeploymentLabel): string {
  const target = num(event, "for_deployment");
  const who = target == null ? t("automation.preempt.someone") : name ? name(target) : t("automation.preempt.who", { id: target });
  const reason = text(event, "reason");
  const why = t(`automation.preempt.${reason}`, { who, defaultValue: "" }) || t("automation.preempt.other", { who });
  return event.params?.abort === true ? why + t("automation.preempt.abort") : why;
}

/**
 * DeploymentLabel words the deployment an entry acted for, given its id; by
 * default "部署 #id". A caller that knows names (the scheduling history) puts
 * them, or a marker it replaces with a link, in its place.
 */
export type DeploymentLabel = (id: number) => string;

/** Word one automation entry from its code and params. */
export function automationEventText(t: TFunction<"deployments">, event: InstanceEvent, code: string, name?: DeploymentLabel): string {
  const trigger = text(event, "trigger");
  const level = num(event, "level") ?? "";
  const instances = shortIDs(list(event, "instances"));
  const idle = num(event, "idle_sec");
  const preempt = trigger === "preempt";
  const cause = preempt
    ? preemptCause(t, event, name)
    : trigger ? t(`automation.cause.${trigger}`, { defaultValue: "", idle: idle != null ? durationText(t, idle) : "" }) : "";
  const waited = num(event, "waited_sec");
  const yielded = list(event, "yielded");
  const action = text(event, "action");
  const role = text(event, "role");
  // A failed sleep ordered to give GPUs to another deployment is not a
  // scheduled one: it has its own wording. A yield for another tenant's
  // deployment comes without its name (for_other_tenant), and says so.
  const key =
    code === "SCHEDULE_ACTION_FAILED" && preempt
      ? `${code}_preempt`
      : code === "YIELDED_FOR_WAKE" && event.params?.for_other_tenant === true
        ? `${code}_other_tenant`
        : code === "SCHEDULE_ACTION_SKIPPED" && event.params?.reason_code === "SLEEP_WAKE_IN_FLIGHT"
          ? `${code}_wake_in_flight`
          : code;
  // An overlap names the other deployment awake on the card, as a yield
  // names whom it was for.
  const other = num(event, "for_deployment");
  // A wake not landed names how long a wake has to land.
  const limitSec = num(event, "limit_sec");
  const rendered = t(`instance.event.${key}`, {
    cause,
    level,
    instances,
    replicas: num(event, "replicas") ?? "",
    roleNote: role ? t("operator.roleNote", { role: t(`detail.pd.role.${role}`, { defaultValue: role }) }) : "",
    waited: waited != null ? durationText(t, waited) : "",
    yielded: yielded.length > 0 ? t("automation.yieldedNote", { names: yielded.join(", ") }) : "",
    action: action ? t(`automation.action.${action}`, { defaultValue: action }) : "",
    reason: text(event, "reason"),
    deployment: text(event, "deployment"),
    other: other == null ? t("automation.preempt.someone") : name ? name(other) : t("automation.preempt.who", { id: other }),
    gpu: num(event, "gpu") ?? "",
    limit: limitSec != null ? durationText(t, limitSec) : "",
    defaultValue: "",
  });
  return rendered.trim() || event.message?.trim() || code;
}
