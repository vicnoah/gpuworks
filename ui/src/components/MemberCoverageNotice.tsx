import { useTranslation } from "react-i18next";
import type { MemberCoverage } from "../api/http";
import { Notice } from "../ui-kit/Notice";

// MemberCoverageNotice says, above a list or a chart of member-local data
// (logs, metric samples), that some control-plane member did not answer:
// what it holds is a gap in what is shown, not zero (ADR 0120 decision
// 4.2). It renders nothing when every member answered or on a single
// server. The members come from the server; several reads on one page pass
// their coverages together.
export function MemberCoverageNotice({ coverages, className }: { coverages: (MemberCoverage | null | undefined)[]; className?: string }) {
  const { t } = useTranslation("monitoring");
  const members = new Set<string>();
  let partial = false;
  for (const c of coverages) {
    if (!c?.partial) continue;
    partial = true;
    for (const m of c.unavailable_members ?? []) members.add(m);
  }
  if (!partial) return null;
  const title = members.size > 0
    ? t("memberCoverage.unavailable", { members: [...members].sort().join(", ") })
    : t("memberCoverage.membershipUnknown");
  return <Notice className={className} tone="warning" title={title} />;
}
