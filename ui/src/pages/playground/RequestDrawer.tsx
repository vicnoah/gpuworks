import { Button, Drawer, Input, Space, Tag, message } from "antd";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { apiResponseError } from "../../apiError";
import { toast } from "../../components/ui/toast";
import type { PlaygroundOperation } from "./types";

export default function RequestDrawer({ operation, model, body, onSend, description }: { description?: string; operation?: PlaygroundOperation; model: string; body: Record<string, unknown>; onSend: (raw: string) => void }) {
  const { t } = useTranslation("playground");
  const [open, setOpen] = useState(false);
  const [raw, setRaw] = useState("");
  const presetKey = `playground.presets.${model}.${operation?.type || ""}`;
  useEffect(() => { if (open) setRaw(JSON.stringify(body, null, 2)); }, [body, open]);
  if (!operation || !model) return null;
  const savePreset = () => {
    try {
      localStorage.setItem(presetKey, raw);
      message.success(t("requestDrawer.presetSaved"));
    } catch {
      toast.error(t("requestDrawer.presetSaveFailed"));
    }
  };
  const loadPreset = () => {
    const value = localStorage.getItem(presetKey);
    if (value) setRaw(value);
    else message.info(t("requestDrawer.noPreset"));
  };
  const skeleton = async () => {
    const route = operation.discovery?.find((item) => item.endpoint === "/openapi.json");
    if (!route) return;
    try {
      const response = await fetch(`/api/v1/playground/openapi.json?model=${encodeURIComponent(model)}`, { credentials: "include" });
      if (!response.ok) throw await apiResponseError(response, "OpenAPI discovery failed");
      const schema = await response.json() as any;
      const declared = schema.paths?.[operation.endpoint]?.post?.requestBody?.content?.["application/json"]?.schema;
      const content = resolveOpenAPISchema(schema, declared);
      const skeletonBody: Record<string, unknown> = { ...body };
      for (const name of content?.required || []) {
        if (skeletonBody[name] === undefined) skeletonBody[name] = name === "model" ? model : "";
      }
      skeletonBody.model = model;
      setRaw(JSON.stringify(skeletonBody, null, 2));
    } catch (error) { message.error((error as Error).message); }
  };
  return <>
    <Button onClick={() => setOpen(true)} aria-label={t("requestDrawer.button")}>{t("requestDrawer.button")}</Button>
    <Drawer
      open={open}
      title={t("requestDrawer.title")}
      width={680}
      onClose={() => setOpen(false)}
      extra={<Space><Button onClick={skeleton}>{t("requestDrawer.skeleton")}</Button><Button onClick={savePreset}>{t("requestDrawer.savePreset")}</Button><Button onClick={loadPreset}>{t("requestDrawer.loadPreset")}</Button><Button type="primary" onClick={() => { onSend(raw); setOpen(false); }}>{t("requestDrawer.send")}</Button></Space>}
    >
      <Space direction="vertical" style={{ width: "100%" }}>
        <Space><Tag>{operation.mode === "realtime" ? "GET" : "POST"}</Tag><code>{operation.endpoint}</code></Space>
        {description && <p>{description}</p>}
        <Input.TextArea aria-label={t("requestDrawer.rawBody")} className="font-mono" value={raw} onChange={(event) => setRaw(event.target.value)} autoSize={{ minRows: 16, maxRows: 24 }} />
      </Space>
    </Drawer>
  </>;
}

function resolveOpenAPISchema(document: any, schema: any): any {
  if (!schema?.$ref || typeof schema.$ref !== "string" || !schema.$ref.startsWith("#/")) return schema;
  return schema.$ref.slice(2).split("/").reduce((value: any, token: string) => value?.[token.split("~1").join("/").split("~0").join("~")], document);
}
