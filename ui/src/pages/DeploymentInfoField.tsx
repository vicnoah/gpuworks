import type { ReactNode } from "react";
import ClippedText from "../ui-kit/ClippedText";

type FieldProps = { label: string; hint?: ReactNode; children: ReactNode };

export function DeploymentInfoList({ children, className = "" }: { children: ReactNode; className?: string }) {
  return <div className={`deployment-field-table ${className}`}><table><tbody>{children}</tbody></table></div>;
}

export default function DeploymentInfoField({ label, hint, children }: FieldProps) {
  return <tr>
    <th scope="row"><span className="deployment-table-label">
      <ClippedText value={label} axis="vertical" className="deployment-table-label-text" />
      {hint}
    </span></th>
    <td><div className="deployment-table-value">{children}</div></td>
  </tr>;
}
