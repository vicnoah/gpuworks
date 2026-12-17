import { Notice } from "../ui-kit/Notice";
import { Progress } from "../pages/DeploymentControls";
import { useMemo } from "react";
import { useTranslation } from "react-i18next";
import type { Instance, MetricSeries } from "../api";
import { useInstanceMetricSeries } from "../instanceMetricSeries";
import { MemberCoverageNotice } from "./MemberCoverageNotice";
import { useMetricWindow } from "./MetricWindow";
import { ratioSeries } from "./InferenceMetricsPanel";
import { colors } from "../theme/tokens";
import { formatBytes } from "../format";

const METRICS = {
  memoryHits: "gpuworks_infer_kv_memory_hits_total",
  memoryQueries: "gpuworks_infer_kv_memory_queries_total",
  diskHits: "gpuworks_infer_kv_disk_hits_total",
  diskQueries: "gpuworks_infer_kv_disk_queries_total",
  diskWriteFailures: "gpuworks_infer_kv_disk_write_failures_total",
  diskUsed: "gpuworks_kv_disk_used_bytes",
  diskLimit: "gpuworks_kv_disk_limit_bytes",
} as const;

// KVTierPanel says where this instance's KV cache actually lives. The three
// tiers have three different sources of truth: the GPU tier is the VRAM bar
// above, the memory tier is engine-reported only, and the disk tier's size is
// measured by the agent because the engine never reports it. A tier the
// deployment configured but the engine does not report is shown as configured
// and labelled, never as a zero. A deployment that selects a KV offload
// backend (ADR 0069) keeps neither engine tier. The backend this instance
// keeps is the server's answer (backend, scoped to the instance's PD role):
// both tiers name it, and an instance the server names none for (a PD
// decoder) shows both tiers off.
export default function KVTierPanel({ params, instanceUuid, backend }: { params?: Record<string, unknown>; instanceUuid: string; backend?: Instance["kv_offload_backend"] }) {
  const { t } = useTranslation("deployments");
  const selectsBackend = typeof params?.kv_offload_backend === "string" && params.kv_offload_backend !== "";
  const backendLabel = backend?.label ?? "";
  const memoryGiB = selectsBackend ? 0 : Number(params?.kv_offloading_size ?? 0);
  const diskEnabled = !selectsBackend && Boolean(params?.kv_disk_offload);
  const diskDir = String(params?.shared_kv_dir ?? "");

  const [selection] = useMetricWindow();
  const memoryHits = useInstanceMetricSeries(METRICS.memoryHits, instanceUuid, selection);
  const memoryQueries = useInstanceMetricSeries(METRICS.memoryQueries, instanceUuid, selection);
  const diskHits = useInstanceMetricSeries(METRICS.diskHits, instanceUuid, selection);
  const diskQueries = useInstanceMetricSeries(METRICS.diskQueries, instanceUuid, selection);
  const diskWriteFailures = useInstanceMetricSeries(METRICS.diskWriteFailures, instanceUuid, selection);
  const diskUsed = useInstanceMetricSeries(METRICS.diskUsed, instanceUuid, selection);
  const diskLimit = useInstanceMetricSeries(METRICS.diskLimit, instanceUuid, selection);

  const memoryHitRate = useHitRate(memoryHits.data?.items ?? [], memoryQueries.data?.items ?? []);
  const diskHitRate = useHitRate(diskHits.data?.items ?? [], diskQueries.data?.items ?? []);
  const usedBytes = latest(diskUsed.data?.items ?? []);
  const limitBytes = latest(diskLimit.data?.items ?? []);
  const failures = windowDelta(diskWriteFailures.data?.items ?? []);

  const error = [memoryHits, memoryQueries, diskHits, diskQueries, diskUsed, diskLimit, diskWriteFailures].find((query) => query.error)?.error;

  return (
    <div style={{ marginTop: 12 }}>
      <span className="block mb-1.5 font-semibold">{t("kvTier.title")}</span>
      {error && <Notice tone="danger" title={t("metrics.loadFailed")}>{error.message}</Notice>}
      <MemberCoverageNotice className="mb-2" coverages={[memoryHits, memoryQueries, diskHits, diskQueries, diskUsed, diskLimit, diskWriteFailures].map((query) => query.data)} />
      <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fit, minmax(200px, 1fr))", gap: 12 }}>
        <Tier title={t("kvTier.gpu")}>
          <span className="text-fg-muted text-label">{t("kvTier.gpuDetail")}</span>
        </Tier>

        <Tier title={t("kvTier.memory")}>
          {memoryGiB > 0 ? (
            <>
              <span>{t("kvTier.capacityGiB", { gib: memoryGiB })}</span>
              <HitRate rate={memoryHitRate} t={t} />
            </>
          ) : (
            <TierOff backendLabel={backendLabel} t={t} />
          )}
        </Tier>

        <Tier title={t("kvTier.disk")}>
          {diskEnabled ? (
            <>
              <span className="text-label break-all">{diskDir}</span>
              {usedBytes != null && limitBytes != null && limitBytes > 0 ? (
                <>
                  <Progress
                    percent={Math.min(100, Math.round((usedBytes / limitBytes) * 100))}
                    size="small"
                    showInfo={false}
                    aria-label={t("kvTier.usage")}
                  />
                  <span className="text-label">
                    {t("kvTier.usage")}: {formatSize(usedBytes)} / {formatSize(limitBytes)}
                  </span>
                </>
              ) : (
                <span className="text-fg-muted text-label">{t("kvTier.awaitingAgent")}</span>
              )}
              <HitRate rate={diskHitRate} t={t} />
              {failures > 0 && (
                <span className="text-fg-danger text-label" role="alert">
                  {t("kvTier.writeFailures", { count: failures })}
                </span>
              )}
            </>
          ) : (
            <TierOff backendLabel={backendLabel} t={t} />
          )}
        </Tier>
      </div>
    </div>
  );
}

function TierOff({ backendLabel, t }: { backendLabel: string; t: (key: string, options?: Record<string, unknown>) => string }) {
  return <span className="text-fg-muted">{backendLabel ? t("kvTier.managedBy", { label: backendLabel }) : t("kvTier.disabled")}</span>;
}

function Tier({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <div style={{ border: `1px solid ${colors.borderSoft}`, borderRadius: "var(--radius-panel)", padding: 12, background: colors.white }}>
      <span className="text-fg-muted block text-label mb-1">{title}</span>
      <div style={{ display: "flex", flexDirection: "column", gap: 4 }}>{children}</div>
    </div>
  );
}

function HitRate({ rate, t }: { rate?: number; t: (key: string, options?: Record<string, unknown>) => string }) {
  if (rate == null) {
    return <span className="text-fg-muted text-label">{t("kvTier.hitRate")}: {t("kvTier.engineSilent")}</span>;
  }
  return <span className="text-label">{t("kvTier.hitRate")}: {(rate * 100).toFixed(1)}%</span>;
}

// useHitRate reuses the window-ratio derivation the inference metrics panel
// already owns, so a hit rate means the same thing wherever it is shown.
function useHitRate(hits: MetricSeries[], queries: MetricSeries[]): number | undefined {
  return useMemo(() => latest(ratioSeries(hits, queries)), [hits, queries]);
}

function latest(series: MetricSeries[]): number | undefined {
  for (let i = series.length - 1; i >= 0; i--) {
    const points = series[i].points;
    if (points?.length) return points[points.length - 1][1];
  }
  return undefined;
}

// windowDelta is how much a cumulative counter advanced over the window. A
// counter that restarted with the engine reads as no advance rather than as a
// large negative one.
function windowDelta(series: MetricSeries[]): number {
  let total = 0;
  for (const item of series) {
    const points = item.points ?? [];
    for (let i = 1; i < points.length; i++) {
      const delta = points[i][1] - points[i - 1][1];
      if (delta > 0) total += delta;
    }
  }
  return total;
}

const formatSize = (value: number) => formatBytes(value, { compact: true });
