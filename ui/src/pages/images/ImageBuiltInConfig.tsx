import { Card, CardContent, CardHeader, CardTitle } from "../../components/ui/card";
import { Badge } from "../../components/ui/badge";
import { useTranslation } from "react-i18next";
import type { ImageCatalogEntry, ImageInspection } from "../../api";
import { HelpTip } from "../../ui-kit/HelpTip";

type Props = {
  version: ImageCatalogEntry;
  // The last node inspection of this version, if any: read on request and
  // shown as the image's own configuration, never stored (ADR 0031).
  inspection: { nodeUUID: string; result: ImageInspection } | null;
  nodeName: (nodeUUID: string) => string;
};

export default function ImageBuiltInConfig({ version, inspection, nodeName }: Props) {
  const { t } = useTranslation("images");
  const inspected = inspection?.result;
  return (
    <Card className="mt-3">
      <CardHeader><CardTitle className="text-body font-semibold">{t("detail.builtInTitle")}</CardTitle></CardHeader>
      <CardContent className="grid min-w-0 gap-1.5 text-body [overflow-wrap:anywhere]">
        {version.driver_requirement && (
          <p>{t("detail.driverRequirement", { value: version.driver_requirement })}</p>
        )}
        {inspection && inspected ? (
          <>
            <p className="text-fg-muted">{t("detail.builtInFrom", { node: nodeName(inspection.nodeUUID) })}</p>
            <p>
              ENTRYPOINT: <code>{inspected.entrypoint?.length ? JSON.stringify(inspected.entrypoint) : t("detail.builtInNone")}</code>
            </p>
            <p>
              CMD: <code>{inspected.cmd?.length ? JSON.stringify(inspected.cmd) : t("detail.builtInNone")}</code>
            </p>
            {Object.keys(inspected.env || {}).length > 0 && (
              <p>
                ENV:{" "}
                {Object.entries(inspected.env || {}).map(([key, value]) => (
                  <Badge key={key} size="sm" status="neutral" className="h-auto whitespace-normal">{key}={value}</Badge>
                ))}
              </p>
            )}
            {(inspected.volumes?.length || 0) > 0 && (
              <p>
                VOLUME: <code>{(inspected.volumes || []).join(" ")}</code>
              </p>
            )}
          </>
        ) : (
          <p className="text-fg-muted">{t("detail.builtInHint")} <HelpTip content={t("detail.builtInHelp")} /></p>
        )}
      </CardContent>
    </Card>
  );
}
