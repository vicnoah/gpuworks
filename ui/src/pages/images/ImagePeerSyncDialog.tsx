import { Button } from "../../components/ui/button";
import { Dialog, DialogContent, DialogHeader, DialogTitle, DialogDescription, DialogFooter } from "../../components/ui/dialog";
import { Field, FieldLabel, FieldDescription } from "../../components/ui/field";
import { NumberInput } from "../../ui-kit/NumberInput";
import { Notice } from "../../ui-kit/Notice";
import { OptionSelect } from "../../ui-kit/OptionSelect";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import type { ImageCatalogEntry } from "../../api";

export type PeerSyncSource = { uuid: string; label: string };

type Props = {
  open: boolean;
  version: ImageCatalogEntry | null;
  /** Human label of the target node, for the dialog title. */
  nodeLabel: string;
  /** Nodes that hold this image and have a live agent session. */
  sources: PeerSyncSource[];
  /** The source of the failed attempt being retried, when it is still usable. */
  initialSource?: string;
  /** The failed attempt's limit in KiB/s, prefilled for a retry only. */
  initialRateKiB?: number;
  onCancel: () => void;
  /** Rejects with the server's reason when the source cannot reach the target. */
  onProbe: (sourceNode: string) => Promise<unknown>;
  /** Rejects with the server's reason; the dialog stays open to show it. */
  onStart: (sourceNode: string, rateLimitKiB: number) => Promise<void>;
};

/**
 * ImagePeerSyncDialog copies an image from the chosen source. The start
 * button stays locked until a real direct or relayed transport probe passes.
 */
export default function ImagePeerSyncDialog({
  open,
  version,
  nodeLabel,
  sources,
  initialSource,
  initialRateKiB,
  onCancel,
  onProbe,
  onStart,
}: Props) {
  const { t } = useTranslation("images");
  const { t: common } = useTranslation("common");
  const [source, setSource] = useState<string>();
  const [rateMiB, setRateMiB] = useState<number | null>(null);
  const [probe, setProbe] = useState<{ state: "idle" | "running" | "ok" | "failed"; error?: string; transport?: "direct" | "relay" }>({ state: "idle" });
  const [starting, setStarting] = useState(false);
  const [startError, setStartError] = useState<string | null>(null);

  const probeSession = useRef(0);

  useEffect(() => {
    if (!open) return;
    const usable = sources.some((item) => item.uuid === initialSource);
    setSource(usable ? initialSource : sources.length === 1 ? sources[0].uuid : undefined);
    setRateMiB(initialRateKiB && initialRateKiB > 0 ? initialRateKiB / 1024 : null);
    setProbe({ state: "idle" });
    setStarting(false);
    setStartError(null);
    return () => { probeSession.current += 1; };
  }, [open, initialSource, initialRateKiB]);

  const runProbe = async () => {
    if (!source) return;
    const session = probeSession.current;
    setProbe({ state: "running" });
    setStartError(null);
    try {
      const result = await onProbe(source);
      if (session !== probeSession.current) return;
      const transport = result && typeof result === "object" && "transport" in result
        && (result.transport === "direct" || result.transport === "relay") ? result.transport : undefined;
      setProbe({ state: "ok", transport });
    } catch (e) {
      if (session !== probeSession.current) return;
      setProbe({ state: "failed", error: e instanceof Error ? e.message : String(e) });
    }
  };

  const submit = async () => {
    if (!source || probe.state !== "ok") return;
    setStarting(true);
    setStartError(null);
    try {
      await onStart(source, rateMiB && rateMiB > 0 ? Math.round(rateMiB * 1024) : 0);
    } catch (e) {
      setStartError(e instanceof Error ? e.message : t("action.pullFailed"));
    } finally {
      setStarting(false);
    }
  };

  return (
    <Dialog open={open} onOpenChange={(next, details) => {
      if (next) return;
      if (starting) details.cancel();
      else onCancel();
    }}>
      <DialogContent size="lg" className="image-typography flex max-h-[calc(100dvh-2rem)] flex-col" nestedBackdrop closeButtonLabel={common("actions.close")} closeButtonDisabled={starting}>
        <DialogHeader className="shrink-0">
          <DialogTitle className="break-words">{t("nodeTable.peerDialog.title", { ref: version?.image_ref ?? "", node: nodeLabel })}</DialogTitle>
          <DialogDescription>{t("nodeTable.peerDialog.description")}</DialogDescription>
        </DialogHeader>
        <div data-slot="dialog-body" className="min-h-0 space-y-4 overflow-y-auto">
          <Field>
            <FieldLabel htmlFor="peer-sync-source">{t("nodeTable.peerDialog.source")}</FieldLabel>
            <OptionSelect id="peer-sync-source" aria-label={t("nodeTable.peerDialog.source")}
              placeholder={t("nodeTable.peerDialog.sourcePlaceholder")} value={source}
              disabled={starting || probe.state === "running"}
              options={sources.map((item) => ({ value: item.uuid, label: item.label }))}
              onChange={(value) => {
                setSource(value);
                setProbe({ state: "idle" });
                setStartError(null);
              }} />
          </Field>
          <Field>
            <FieldLabel htmlFor="peer-sync-rate">{t("nodeTable.rateLimit")}</FieldLabel>
            <div className="flex items-center gap-2">
              <NumberInput id="peer-sync-rate" aria-label={t("nodeTable.rateLimit")} value={rateMiB}
                min={0} step={10} disabled={starting} onChange={setRateMiB} placeholder={t("nodeTable.unlimited")} />
              <span className="text-body text-fg-muted">MiB/s</span>
            </div>
            <FieldDescription>{t("nodeTable.peerDialog.rateHelp")}</FieldDescription>
          </Field>
          <div className="flex flex-wrap items-center gap-2">
            <Button type="button" disabled={!source || starting} loading={probe.state === "running"} onClick={() => void runProbe()}>
              {t("nodeTable.testTransport")}
            </Button>
            {probe.state === "idle" && <span className="text-body text-fg-muted">{t("nodeTable.peerDialog.probeHint")}</span>}
          </div>
          {probe.state === "ok" && <Notice role="status" title={t(probe.transport === "relay" ? "nodeTable.peerDialog.probeRelay" : probe.transport === "direct" ? "nodeTable.peerDialog.probeDirect" : "nodeTable.peerDialog.probeOk")} />}
          {probe.state === "failed" && <Notice tone="danger" role="alert" title={t("nodeTable.peerDialog.probeFailed")}>{probe.error}</Notice>}
          {startError && <Notice tone="danger" role="alert" title={startError} />}
        </div>
        <DialogFooter className="shrink-0">
          <Button type="button" disabled={starting} onClick={onCancel}>{t("common.cancel")}</Button>
          <Button type="button" variant="primary" loading={starting} aria-busy={starting} disabled={!source || probe.state !== "ok"}
            onClick={() => void submit()}>{t("nodeTable.peerDialog.start")}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
