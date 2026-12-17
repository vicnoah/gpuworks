import { MetricCard } from "./ui/metric-card";
import { Alert } from "../pages/DeploymentControls";
import { Activity, useCallback, useMemo, useState, type ReactNode } from "react";
import { type MetricPoint, type MetricSeries } from "../api";
import TimeSeriesChart, { autoValueFmt, defaultSeriesName } from "./TimeSeriesChart";
import { MemberCoverageNotice } from "./MemberCoverageNotice";
import { firstWindow, useInstanceMetricSeries, rateSeries } from "../instanceMetricSeries";
import { StageCharts, useInstanceStages } from "./InstanceStagePanel";
import { RangeHeader, useMetricRange, useMetricWindow } from "./MetricWindow";
import { HelpTip } from "../ui-kit/HelpTip";
import { Tabs, TabsList, TabItem, TabPanel } from "./ui/tabs";
import type { TimeRangeSelection } from "../timeRange";
import { useTranslation } from "react-i18next";

const METRICS = {
  running: "gpuworks_infer_requests_running",
  waiting: "gpuworks_infer_requests_waiting",
  cache: "gpuworks_infer_gpu_cache_usage_percent",
  promptTokens: "gpuworks_infer_prompt_tokens_total",
  generationTokens: "gpuworks_infer_generation_tokens_total",
  kvHits: "gpuworks_infer_kv_hits_total",
  kvQueries: "gpuworks_infer_kv_queries_total",
  kvHitRateInstant: "gpuworks_infer_kv_hit_rate_instant",
  specAcceptedTokens: "gpuworks_infer_spec_accepted_tokens_total",
  specDraftTokens: "gpuworks_infer_spec_draft_tokens_total",
  specAcceptRateInstant: "gpuworks_infer_spec_accept_rate",
} as const;

export default function InferenceMetricsPanel({ instanceUuid, historical = false, gpu, cacheTiers }: {
  instanceUuid: string;
  historical?: boolean;
  gpu?: (selection: TimeRangeSelection) => ReactNode;
  cacheTiers?: ReactNode;
}) {
  const { t } = useTranslation("deployments");
  const [selection, setSelection] = useMetricWindow();
  const [selectedGroup, setGroup] = useState("requests");
  const group = selectedGroup === "gpu" && !gpu ? "requests" : selectedGroup;
  const eff = useMetricRange(selection);
  const running = useInstanceMetricSeries(METRICS.running, instanceUuid, selection);
  const waiting = useInstanceMetricSeries(METRICS.waiting, instanceUuid, selection);
  const cache = useInstanceMetricSeries(METRICS.cache, instanceUuid, selection);
  const promptTokens = useInstanceMetricSeries(METRICS.promptTokens, instanceUuid, selection);
  const generationTokens = useInstanceMetricSeries(METRICS.generationTokens, instanceUuid, selection);
  const kvHits = useInstanceMetricSeries(METRICS.kvHits, instanceUuid, selection);
  const kvQueries = useInstanceMetricSeries(METRICS.kvQueries, instanceUuid, selection);
  const kvHitRateInstant = useInstanceMetricSeries(METRICS.kvHitRateInstant, instanceUuid, selection);
  const specAcceptedTokens = useInstanceMetricSeries(METRICS.specAcceptedTokens, instanceUuid, selection);
  const specDraftTokens = useInstanceMetricSeries(METRICS.specDraftTokens, instanceUuid, selection);
  const specAcceptRateInstant = useInstanceMetricSeries(METRICS.specAcceptRateInstant, instanceUuid, selection);

  const cachePercentSeries = useMemo(() => asPercent(cache.data?.items ?? []), [cache.data]);
  const promptRate = useMemo(() => rateSeries(promptTokens.data?.items ?? []), [promptTokens.data]);
  const generationRate = useMemo(() => rateSeries(generationTokens.data?.items ?? []), [generationTokens.data]);
  const concurrencySeries = useMemo(() => [
    ...withMetricLabel(running.data?.items ?? [], "running"),
    ...withMetricLabel(waiting.data?.items ?? [], "waiting"),
  ], [running.data, waiting.data]);
  const concurrencySeriesName = useCallback((labels: Record<string, string>, index: number) => {
    if (labels.metric === "running") return t("instanceMetrics.running");
    if (labels.metric === "waiting") return t("instanceMetrics.waitingRequests");
    return defaultSeriesName(labels, index);
  }, [t]);
  // vLLM reports cumulative counters, so the window ratio is the precise
  // metric; SGLang only reports an instantaneous gauge, which is used as the
  // fallback when the counter pair is absent. The two are rendered under the
  // same card but never merged into one series.
  const kvWindowSeries = useMemo(
    () => ratioSeries(kvHits.data?.items ?? [], kvQueries.data?.items ?? []),
    [kvHits.data, kvQueries.data],
  );
  const kvCardSeries = useMemo(
    () => (hasPoints(kvWindowSeries) ? kvWindowSeries : kvHitRateInstant.data?.items ?? []),
    [kvWindowSeries, kvHitRateInstant.data],
  );
  const specWindowSeries = useMemo(
    () => ratioSeries(specAcceptedTokens.data?.items ?? [], specDraftTokens.data?.items ?? []),
    [specAcceptedTokens.data, specDraftTokens.data],
  );
  const specCardSeries = useMemo(
    () => (hasPoints(specWindowSeries) ? specWindowSeries : specAcceptRateInstant.data?.items ?? []),
    [specWindowSeries, specAcceptRateInstant.data],
  );
  // Counters that exist but never advanced mean the engine reports the metric
  // while no qualifying traffic happened yet — a different state from the
  // engine not exposing the metric at all.
  const kvCountersReported = hasPoints(kvHits.data?.items) || hasPoints(kvQueries.data?.items);
  const specCountersReported = hasPoints(specAcceptedTokens.data?.items) || hasPoints(specDraftTokens.data?.items);
  const stages = useInstanceStages(instanceUuid, selection);
  // Token counters the engine does not export are not the gateway's to
  // supply here: the gateway counts per deployment, not per instance, so
  // the deployment-wide figure lives in the deployment's panel.
  const tokensReported = hasPoints(promptTokens.data?.items) || hasPoints(generationTokens.data?.items);
  const queries = [running, waiting, cache, promptTokens, generationTokens, kvHits, kvQueries, kvHitRateInstant,
    specAcceptedTokens, specDraftTokens, specAcceptRateInstant];
  const error = queries.find((query) => query.error)?.error;
  const all = [...queries, ...Object.values(stages)];
  const empty = !all.some((query) => query.error || hasPoints(query.data?.items));
  const settled = all.every((query) => !query.loading);
  const runningNow = latest(running.data?.items ?? []);
  const waitingNow = latest(waiting.data?.items ?? []);
  // Cache gauges are 0..1 fractions on both engines; percentScaled renders
  // them (and any already-percent value) as percentages.
  const cacheNow = latest(cache.data?.items ?? []);
  const promptNow = latest(promptRate);
  const generationNow = latest(generationRate);

  return (
    <div className="deployment-metric-panel">
      {error ? <Alert type="error" showIcon message={t("metrics.loadFailed")} description={error.message} style={{ marginBottom: 12 }} /> :
        empty && <Alert type="info" showIcon role="status" style={{ marginBottom: 12 }}
          message={(historical || selection.kind === "custom") && settled ? t("metrics.emptyWindow") : t("instanceMetrics.waiting")}
          description={historical || selection.kind === "custom" ? undefined : t("instanceMetrics.waitingDescription")} />}
      <MemberCoverageNotice className="mb-3" coverages={[running, waiting, cache, promptTokens, generationTokens, kvHits, kvQueries, kvHitRateInstant, specAcceptedTokens, specDraftTokens, specAcceptRateInstant].map((q) => q.data)} />
      {(historical || selection.kind === "custom") && [runningNow, waitingNow, cacheNow, promptNow, generationNow].some(v => v != null) && (
        <span className="text-fg-muted">{t("instanceMetrics.lastInWindow")}</span>
      )}
      <div className="deployment-metrics-summary" role="region" aria-label={t("instance.tab.metrics")} tabIndex={0}>
        <MetricStat title={t("instanceMetrics.running")} value={runningNow} />
        <MetricStat title={t("instanceMetrics.waitingRequests")} value={waitingNow} />
        <MetricStat title={t("instanceMetrics.gpuCache")} value={cacheNow != null ? percentScaled(cacheNow) : undefined} suffix="%" />
        <MetricStat title={t("instanceMetrics.promptThroughput")} value={promptNow} suffix="tok/s" precision={1} />
        <MetricStat title={t("instanceMetrics.generationThroughput")} value={generationNow} suffix="tok/s" precision={1} />
      </div>
      <Tabs variant="segment" value={group} onValueChange={setGroup}>
        <RangeHeader selection={selection} onChange={setSelection} beyondRetention={eff.beyondRetention}
          retentionHours={eff.retentionHours} retentionError={eff.retentionError}>
          <TabsList aria-label={t("instanceMetrics.groupLabel")} className="max-w-full overflow-x-auto">
            <TabItem value="requests" label={t("instanceMetrics.requestsGroup")} />
            <TabItem value="cache" label={t("instanceMetrics.cacheGroup")} />
            {gpu && <TabItem value="gpu" label={t("instanceMetrics.gpuGroup")} />}
          </TabsList>
        </RangeHeader>
        <TabPanel value="requests">
          <div className="deployment-metric-charts">
            <ChartCard title={t("instanceMetrics.requestConcurrency")} description={t("instanceMetrics.requestConcurrencyDescription")}>
              <TimeSeriesChart
                height={190}
                series={concurrencySeries}
                seriesName={concurrencySeriesName}
                xRange={firstWindow(running, waiting)}
                valueFmt={(v) => v.toFixed(0)}
                integer
              />
            </ChartCard>
            <StageCharts {...stages} />
            <ChartCard title={t("metrics.tokenThroughput")} description={t("instanceMetrics.counterRate")}>
              {settled && !tokensReported ? (
                <Unreported text={t("instanceMetrics.tokensUnavailable")} />
              ) : (
                <TimeSeriesChart height={190} series={[...withMetricLabel(promptRate, "prompt"), ...withMetricLabel(generationRate, "generation")]}
                  seriesName={labels => t(labels.metric === "prompt" ? "instanceMetrics.promptThroughput" : "instanceMetrics.generationThroughput")}
                  xRange={firstWindow(promptTokens, generationTokens)}
                  unit="tok/s" valueFmt={autoValueFmt} />
              )}
            </ChartCard>
          </div>
        </TabPanel>
        <TabPanel value="cache">
          <div className="deployment-metric-charts">
            <ChartCard title={t("instanceMetrics.cacheUsage")} description={t("instanceMetrics.cacheUsageDescription")}>
              <TimeSeriesChart height={190} series={cachePercentSeries} xRange={cache.window} yRange={PERCENT_RANGE} unit="%" valueFmt={(v) => v.toFixed(0)} />
            </ChartCard>
            <ChartCard
              title={t("instanceMetrics.specAcceptRate")}
              description={t("instanceMetrics.specAcceptRateDescription")}
              hint={t("instanceMetrics.specAcceptRateScopeHint")}
            >
              <RatioChart series={specCardSeries} xRange={firstWindow(specAcceptedTokens, specDraftTokens, specAcceptRateInstant)} countersReported={specCountersReported} />
            </ChartCard>
            <ChartCard
              title={t("instanceMetrics.kvHitRate")}
              description={t("instanceMetrics.kvHitRateDescription")}
              hint={t("instanceMetrics.kvHitRateScopeHint")}
            >
              <RatioChart series={kvCardSeries} xRange={firstWindow(kvHits, kvQueries, kvHitRateInstant)} countersReported={kvCountersReported} gatewayCounts />
            </ChartCard>
          </div>
          {group === "cache" && cacheTiers}
        </TabPanel>
        {gpu && (
          <TabPanel value="gpu" keepMounted>
            <Activity mode={group === "gpu" ? "visible" : "hidden"}>{gpu(selection)}</Activity>
          </TabPanel>
        )}
      </Tabs>
    </div>
  );
}

// gatewayCounts marks a signal the gateway also measures, per deployment: its
// unreported message then points to the deployment's panel.
function RatioChart({ series, xRange, countersReported, gatewayCounts = false }: { series: MetricSeries[]; xRange?: [number, number]; countersReported: boolean; gatewayCounts?: boolean }) {
  const { t } = useTranslation("deployments");
  const percentSeries = useMemo(() => asPercent(series), [series]);
  if (!hasPoints(series)) {
    return <Unreported text={countersReported ? t("instanceMetrics.metricNoTraffic") : t(gatewayCounts ? "instanceMetrics.metricUnavailableDeployment" : "instanceMetrics.metricUnavailable")} />;
  }
  return (
    <TimeSeriesChart
      height={190}
      series={percentSeries}
      xRange={xRange}
      yRange={PERCENT_RANGE}
      unit="%"
      valueFmt={(v) => v.toFixed(1)}
    />
  );
}

function Unreported({ text }: { text: string }) {
  return (
    <div style={{ height: 190, display: "flex", alignItems: "center", justifyContent: "center", textAlign: "center" }}>
      <span className="text-fg-muted">— {text}</span>
    </div>
  );
}

// Engines disagree on whether ratio gauges are 0..1 fractions or 0..100
// percentages across versions; anything above 1 can only be a percentage.
export function percentScaled(value: number): number {
  return value > 1 ? value : value * 100;
}

// A ratio or usage gauge is bounded: its axis is 0..100 %, not a fit around
// the data (a single 75 % reading would otherwise get an axis reading 1.2).
const PERCENT_RANGE: [number, number] = [0, 100];

// asPercent puts a gauge's points on the 0..100 scale the chart's pinned axis
// uses, once, before drawing: scaling in the label formatter instead read
// each tick by itself, so a fraction axis ticking 0.8, 1.0, 1.2 labelled the
// last as "1.2" and the other two as 80 and 100.
function asPercent(series: MetricSeries[]): MetricSeries[] {
  return series.map((item) => ({ ...item, points: (item.points ?? []).map(([time, value]): MetricPoint => [time, percentScaled(value)]) }));
}

function withMetricLabel(series: MetricSeries[], metric: string): MetricSeries[] {
  return series.map((item) => ({
    labels: { ...item.labels, metric },
    points: item.points ?? [],
  }));
}

function ChartCard({
  title,
  description,
  hint,
  children,
}: {
  title: ReactNode;
  description: string;
  hint?: string;
  children: ReactNode;
}) {
  return (
    <div className="deployment-trend-card">
      <span className="font-semibold">
        {title}
        {hint && <HelpTip className="ml-1.5" label={description} content={hint} />}
      </span>
      <span className="text-fg-muted block text-label mb-2">
        {description}
      </span>
      {children}
    </div>
  );
}

function hasPoints(series?: MetricSeries[] | null): boolean {
  return !!series?.some((item) => item.points?.length > 0);
}

function latest(series: MetricSeries[]): number | undefined {
  for (let i = series.length - 1; i >= 0; i--) {
    const points = series[i].points;
    if (points?.length) return points[points.length - 1][1];
  }
  return undefined;
}

// ratioSeries derives a windowed ratio (e.g. cache hits / queries) from two
// cumulative counter series scraped in the same batch, so timestamps align.
// Windows where either counter reset (engine restart) or the denominator did
// not advance produce no point instead of a fabricated value.
export function ratioSeries(numerator: MetricSeries[], denominator: MetricSeries[]): MetricSeries[] {
  const denomByKey = new Map(denominator.map((item) => [JSON.stringify(item.labels ?? {}), item]));
  return numerator.map((num) => {
    const den = denomByKey.get(JSON.stringify(num.labels ?? {}));
    return {
      labels: num.labels,
      points: den ? toRatioPoints(num.points ?? [], den.points ?? []) : [],
    };
  });
}

function toRatioPoints(num: MetricPoint[], den: MetricPoint[]): MetricPoint[] {
  const denByTime = new Map(den.map((p) => [p[0], p[1]]));
  const out: MetricPoint[] = [];
  let prev: { timeMS: number; num: number; den: number } | null = null;
  for (const point of num) {
    const denValue = denByTime.get(point[0]);
    if (denValue === undefined) continue;
    if (prev) {
      const numDelta = point[1] - prev.num;
      const denDelta = denValue - prev.den;
      if (denDelta > 0 && numDelta >= 0) {
        out.push([point[0], numDelta / denDelta]);
      }
    }
    prev = { timeMS: point[0], num: point[1], den: denValue };
  }
  return out;
}

export function MetricStat({
  title,
  value,
  suffix,
  precision = 0,
}: {
  title: string;
  value?: number;
  suffix?: string;
  precision?: number;
}) {
  return (
    <MetricCard label={title} labelClassName="text-body text-fg-subtle font-normal" valueClassName="text-title font-semibold"
      value={value == null ? "—" : value.toLocaleString(undefined, {minimumFractionDigits:precision, maximumFractionDigits:precision})}
      unit={value==null ? undefined : suffix} />
  );
}
