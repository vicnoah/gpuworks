import type { ReactNode } from "react";
import { Table, TableBody, TableCell, TableHead, TableRow } from "../../components/ui/table";

export function SpecDetailTable({ label, children }: { label: string; children: ReactNode }) {
  return <Table variant="bordered" aria-label={label}>
    <TableBody>{children}</TableBody>
  </Table>;
}

export function SpecDetailRow({ label, children }: { label: string; children: ReactNode }) {
  return <TableRow>
    <TableHead scope="row" className="w-24 border-r border-border-subtle bg-surface-raised px-4 py-2! align-middle font-normal text-fg-muted">{label}</TableHead>
    <TableCell className="px-4 align-middle [overflow-wrap:anywhere]">{children}</TableCell>
  </TableRow>;
}
