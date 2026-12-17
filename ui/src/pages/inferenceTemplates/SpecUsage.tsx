import { useTranslation } from "react-i18next";
import { useNavigate } from "react-router-dom";
import type { InferenceSpec } from "../../api";
import EmptyState from "../../components/EmptyState";
import { Badge } from "../../components/ui/badge";
import { Button } from "../../components/ui/button";
import { Tabs, TabsList, TabItem, TabPanel } from "../../components/ui/tabs";
import { operationLabelKey } from "../../modelInference";
import { playgroundRoute } from "../playground/route";

export default function SpecUsage({ spec, templateID }: { spec: InferenceSpec; templateID?: number }) {
  const { t } = useTranslation("inferenceTemplates");
  const navigate = useNavigate();
  const operations = spec.api?.operations ?? [];

  return <div className="flex min-w-0 flex-col gap-5">
    {!operations.length && <EmptyState compact description={t("detail.noOperations")} />}
    {operations.map((operation) => {
      const title = t(operationLabelKey[operation.type], { defaultValue: operation.type });
      const example = operation.example;
      const route = templateID && playgroundRoute(operation, undefined, { template_id: String(templateID), spec_source: spec.source, spec: spec.name });
      return <section key={operation.type} aria-label={title} className="template-operation-usage grid min-w-0 gap-2 border-b border-border-subtle pb-5 last:border-b-0 last:pb-0">
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <h3 className="m-0 text-base font-semibold text-fg-default">{title}</h3>
          <Badge size="sm">{t(`usageGuide.mode.${operation.mode}`, { defaultValue: operation.mode })}</Badge>
          <Badge size="sm" status="info" className="h-auto! min-h-badge-sm whitespace-normal [overflow-wrap:anywhere]">{operation.endpoint}</Badge>
          {route && <Button size="sm" variant="primary" onClick={() => navigate(route)}>{t("detail.openPlayground")}</Button>}
        </div>
        {example && <Tabs defaultValue="curl" variant="underline" className="min-w-0">
          <TabsList aria-label={t("usageGuide.example")} className="mx-0 mt-0 mb-4 gap-6 px-0">
            <TabItem value="curl" label="curl" className="h-control-md px-0" />
            <TabItem value="python" label="Python" className="h-control-md px-0" />
          </TabsList>
          <TabPanel value="curl"><pre>{example.curl}</pre></TabPanel>
          <TabPanel value="python"><pre>{example.python}</pre></TabPanel>
        </Tabs>}
      </section>;
    })}
  </div>;
}
