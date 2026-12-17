import { useTranslation } from "react-i18next";
import type { TFunction } from "i18next";
import type { TopoTier, Topology } from "../api";
import { colors } from "../theme/tokens";
import { Notice } from "../ui-kit/Notice";
import { HelpTip } from "../ui-kit/HelpTip";

// The tiers a person can tell apart at a glance, fastest first. The tier of
// each link is the server's (TopologyLink.tier); this file only colors it.
const TIERS: TopoTier[] = ["fast", "switch", "host", "cross_cpu"];

const tierColors: Record<TopoTier, { background: string; color: string }> = {
  fast: { background: colors.successSoft, color: colors.successText },
  switch: { background: `color-mix(in oklab, ${colors.chartTeal} 18%, transparent)`, color: colors.ink },
  host: { background: colors.canvas, color: colors.text },
  cross_cpu: { background: colors.dangerSoft, color: colors.dangerText },
  self: { background: colors.borderSoft, color: colors.muted },
  unknown: { background: colors.white, color: colors.muted },
};

function numaList(topology: Topology, t: TFunction<"nodes">): string {
  return (topology.spread?.numa ?? [])
    .map((group) => t("topology.spread.numaGroup", { numa: group.numa, gpus: group.gpus.join(t("topology.spread.listSeparator")) }))
    .join(t("topology.spread.groupSeparator"));
}

// TopologySpreadNotice warns when some of the node's cards talk across CPUs,
// as the server read the matrix (Topology.spread): the one thing about a
// node's topology that decides how fast tensor parallelism over its cards
// can be.
export function TopologySpreadNotice({ topology }: { topology?: Topology }) {
  const { t } = useTranslation("nodes");
  const pairs = topology?.spread?.cross_cpu_pairs ?? [];
  if (!topology || pairs.length === 0) return null;
  const numa = numaList(topology, t);
  const title = (
    <span className="inline-flex items-center gap-1">
      {t("topology.spread.crossTitle", { pairs: pairs.map(([a, b]) => `${a}–${b}`).join(t("topology.spread.listSeparator")) })}
      <HelpTip content={t("topology.spread.crossHelp")} />
    </span>
  );
  return (
    <div style={{ marginBottom: 10 }}>
      <Notice tone="warning" role="alert" title={title}>
        {numa || undefined}
      </Notice>
    </div>
  );
}

// spreadBadge is what the topology header says about the cards' CPUs: crossing
// or not, when the server could tell.
export function spreadBadge(topology: Topology, t: TFunction<"nodes">): { cross: boolean; text: string } | null {
  const spread = topology.spread;
  if (!spread || (topology.gpus?.length ?? 0) < 2) return null;
  if (spread.cross_cpu_pairs.length > 0) return { cross: true, text: t("topology.spread.crossBadge", { count: spread.cross_cpu_pairs.length }) };
  if (spread.numa.length === 0) return null;
  return { cross: false, text: t("topology.spread.sameBadge") };
}

// TopologyMatrix is the link between every two cards, colored by tier: the
// nvidia-smi topo -m matrix a person would otherwise read on the host.
export default function TopologyMatrix({ topology }: { topology?: Topology }) {
  const { t } = useTranslation("nodes");
  const cards = (topology?.gpus ?? []).map((gpu) => gpu.index).sort((a, b) => a - b);
  // Without a matrix (the node reported only its cards' NUMA nodes) there is
  // no link to show.
  if (!topology || cards.length < 2 || !topology.matrix?.length) return null;
  const present = new Set<TopoTier>();
  for (const a of cards) for (const b of cards) if (a !== b) present.add(topology.matrix[a]?.[b]?.tier ?? "unknown");
  const cell = { padding: "4px 8px", textAlign: "center" as const, border: `1px solid ${colors.borderSoft}`, minWidth: 52 };
  return (
    <div style={{ marginTop: 12 }}>
      <div className="text-label" style={{ fontWeight: 600, color: colors.ink, marginBottom: 6 }}>
        {t("topology.matrix.title")}
      </div>
      <div style={{ overflowX: "auto" }}>
        <table role="table" aria-label={t("topology.matrix.title")} style={{ borderCollapse: "collapse", fontSize: 12 }}>
          <thead>
            <tr>
              <th style={{ ...cell, background: colors.canvas }} />
              {cards.map((b) => (
                <th key={b} scope="col" style={{ ...cell, background: colors.canvas, color: colors.ink }}>
                  GPU{b}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {cards.map((a) => (
              <tr key={a}>
                <th scope="row" style={{ ...cell, background: colors.canvas, color: colors.ink }}>
                  GPU{a}
                </th>
                {cards.map((b) => {
                  const link = topology.matrix[a]?.[b];
                  const tier = a === b ? "self" : (link?.tier ?? "unknown");
                  return (
                    <td
                      key={b}
                      title={a === b ? undefined : t(`topology.matrix.tier.${tier}`)}
                      style={{ ...cell, ...tierColors[tier], fontWeight: tier === "cross_cpu" ? 700 : 500 }}
                    >
                      {a === b ? "—" : link?.raw || "?"}
                    </td>
                  );
                })}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <div style={{ marginTop: 8, display: "flex", flexWrap: "wrap", gap: "6px 16px" }}>
        {TIERS.filter((tier) => present.has(tier)).map((tier) => (
          <span key={tier} style={{ display: "inline-flex", alignItems: "center", gap: 6 }}>
            <span style={{ width: 14, height: 14, borderRadius: 3, border: `1px solid ${colors.borderSoft}`, ...tierColors[tier] }} />
            <span className="text-fg-muted text-label">{t(`topology.matrix.tier.${tier}`)}</span>
          </span>
        ))}
      </div>
    </div>
  );
}
