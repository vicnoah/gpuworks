import type { TFunction } from "i18next";
import type { KubeCluster } from "../../api";
import { vendorsText } from "../../kubeClusters";
import type { VendorTranslate } from "../../vendorName";

/** How many nodes joined through a cluster entry, then by the vendor of their cards: "2 nodes · NVIDIA ×2". */
export function joinedText(t: TFunction<"providers">, tKube: TFunction<"kubernetes">, tVendor: VendorTranslate, entry: KubeCluster): string {
  const count = t("clusters.nodes", { count: entry.node_count });
  return entry.vendors?.length ? `${count} · ${vendorsText(tKube, tVendor, entry.vendors)}` : count;
}
