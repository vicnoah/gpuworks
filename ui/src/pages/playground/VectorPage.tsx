import { Button, Empty, Input, Segmented, Select, Space, Typography, message } from "antd";
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { useTranslation } from "react-i18next";
import type { SupportedLanguage } from "../../i18n";
import { localizedText } from "../../i18n/localizedText";
import vectorExamples from "./vectorExamples.json";
import UnsupportedModel from "./UnsupportedModel";
import RequestDrawer from "./RequestDrawer";
import VectorDocumentEditor from "./VectorDocumentEditor";
import { composeRequest } from "./compose";
import { invokeJSON } from "./api";
import { modelsForOperation, operationOf } from "./operations";
import type { OperationType, PlaygroundCatalog } from "./types";
import { candidatesFrom, rerankScores, semanticScores } from "./vectorExperiments";
import type { Candidate, ScoredDocument, VectorDocument } from "./vectorExperiments";

type Mode = "semantic" | "output" | "rerank";
type VectorDraft = {
  query?: string;
  documents: (VectorDocument | { id: number; sample: Record<SupportedLanguage, string> })[];
};
type Output = { kind: "json"; raw: unknown } | { kind: "semantic"; scores: ScoredDocument[] } |
  { kind: "rerank"; scores?: ScoredDocument[]; raw: unknown; incomplete: boolean };

function VectorResults({ output }: { output: Output | undefined }) {
  const { t } = useTranslation("playground");
  if (!output) return <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t("vector.empty")} />;
  if (output.kind === "json") return <pre>{JSON.stringify(output.raw, null, 2)}</pre>;
  const scores = output.scores ?? [];
  const visible = 3;
  const renderRows = (rows: ScoredDocument[], start: number) => <ol start={start} className="playground-vector-scores">
    {rows.map((item, i) => <li key={item.number}>
      <div className="playground-vector-line">
        <strong>{t("vector.rank", { rank: start + i, number: item.number })}</strong>
        <span title={String(item.score)}>{t(output.kind === "rerank" ? "vector.relevance" : "vector.cosine")} {Number(item.score.toPrecision(5))}</span>
      </div>
      <p>{item.text}</p>
    </li>)}
  </ol>;
  return <>
    {output.kind === "rerank" && output.incomplete && <p role="status">{t("vector.incomplete")}</p>}
    {scores.length > 0 && renderRows(scores.slice(0, visible), 1)}
    {scores.length > visible && <details><summary>{t("vector.moreScores", { count: scores.length - visible })}</summary>
      {renderRows(scores.slice(visible), visible + 1)}
    </details>}
    {output.kind === "rerank" && <details><summary>{t("vector.raw")}</summary>
      <pre>{JSON.stringify(output.raw, null, 2)}</pre>
    </details>}
  </>;
}

export default function VectorPage({ catalog }: { catalog: PlaygroundCatalog }) {
  const { t, i18n } = useTranslation("playground");
  const [search, setSearch] = useSearchParams();
  const kind = search.get("operation") === "openai.rerank" ? "rerank" : "embedding";
  const [embeddingMode, setEmbeddingMode] = useState<"semantic" | "output">("semantic");
  const mode: Mode = kind === "rerank" ? kind : embeddingMode;
  const operationType: OperationType = kind === "embedding" ? "openai.embeddings" : "openai.rerank";
  const models = modelsForOperation(catalog.models, operationType);
  const requested = search.get("model") || "";
  const modelID = requested || models[0]?.id || "";
  const model = models.find(item => item.id === modelID);
  const operation = operationOf(model, operationType);
  const declaredExample = operation?.example_input?.[kind === "embedding" ? "input" : "query"];
  const cache = useMemo(() => new Map<string, number[]>(), [modelID, model?.deployment_id, operation?.endpoint]);
  const [customInput, setInput] = useState<string>();
  const input = customInput ?? declaredExample ?? localizedText(vectorExamples.embedding.input, i18n.language);
  const [drafts, setDrafts] = useState<Partial<Record<typeof kind, VectorDraft>>>({});
  const example = vectorExamples[kind];
  const draft: VectorDraft = drafts[kind] ?? {
    documents: Object.values(example.documents).map((sample, id) => ({ id, sample })),
  };
  const query = draft.query ?? declaredExample ?? localizedText(example.query, i18n.language);
  const documents = draft.documents.map(doc => "text" in doc ? doc : { id: doc.id, text: localizedText(doc.sample, i18n.language) });
  const candidates = candidatesFrom(documents);
  const resultInputs = mode === "output" ? input : JSON.stringify([query, ...documents.map(doc => doc.text)]);
  const active = useRef<AbortController | null>(null);
  const [loading, setLoading] = useState(false);
  const [output, setOutput] = useState<Output>();

  function clearResult() {
    active.current?.abort();
    active.current = null;
    setLoading(false);
    setOutput(undefined);
  }
  useLayoutEffect(() => {
    clearResult();
    return () => active.current?.abort();
  }, [mode, cache, resultInputs]);

  useEffect(() => {
    const next = new URLSearchParams(search);
    next.set("operation", operationType);
    if (modelID) next.set("model", modelID); else next.delete("model");
    if (next.toString() !== search.toString()) setSearch(next, { replace: true });
  }, [modelID, operationType, search, setSearch]);

  function changeKind(value: "embedding" | "rerank") {
    const type = value === "embedding" ? "openai.embeddings" : "openai.rerank";
    const compatible = modelsForOperation(catalog.models, type);
    const next = new URLSearchParams(search);
    next.set("operation", type);
    if (!compatible.some(item => item.id === modelID)) next.delete("model");
    setSearch(next, { replace: true });
  }

  const primary = mode === "rerank" ? { query: query.trim(), documents: candidates.map(doc => doc.text) }
    : { input: mode === "output" ? input : [query.trim()] };
  const requestBody = operation ? composeRequest(operation, modelID, primary, {}) : {};

  async function submit(expertJSON?: string) {
    if (!operation || !modelID) return;
    clearResult();
    const request = new AbortController();
    active.current = request;
    setLoading(true);
    async function send(body: Record<string, unknown>) {
      const raw = await invokeJSON(operation!, modelID, body, request.signal);
      request.signal.throwIfAborted();
      return raw;
    }
    try {
      if (mode === "semantic" && expertJSON === undefined) {
        const scores = await semanticScores(candidates, query.trim(), cache,
          texts => send(composeRequest(operation, modelID, { input: texts }, {})), t("vector.invalidVectors"));
        if (!request.signal.aborted) setOutput({ kind: "semantic", scores });
      } else {
        const body = expertJSON === undefined ? requestBody : JSON.parse(expertJSON);
        const raw = await send(body);
        if (mode === "rerank") {
          let submitted: Candidate[] = candidates;
          if (expertJSON !== undefined || body.documents !== primary.documents) {
            // An overridden request may reorder or replace the form documents.
            submitted = Array.isArray(body.documents) ? body.documents.map((value: unknown, i: number) =>
              ({ number: i + 1, text: typeof value === "string" ? value : JSON.stringify(value) })) : [];
          }
          const scores = rerankScores(raw, submitted);
          const expected = Number.isInteger(body.top_n) && body.top_n > 0
            ? Math.min(body.top_n, submitted.length) : submitted.length;
          setOutput({ kind: "rerank", scores, raw, incomplete: !scores || scores.length < expected });
        } else setOutput({ kind: "json", raw });
      }
    } catch (error) {
      if (!request.signal.aborted) message.error((error as Error).message);
    } finally {
      if (active.current === request) {
        active.current = null;
        setLoading(false);
      }
    }
  }

  function updateDraft(changes: Partial<VectorDraft>) {
    setDrafts(current => ({ ...current, [kind]: { ...draft, ...changes } }));
  }
  const ready = mode === "output" ? Boolean(input.trim()) : Boolean(query.trim() && candidates.length);
  const queryField = <div className="playground-vector-field">
    <label htmlFor="playground-vector-query">{t("vector.query")}</label>
    <Input.TextArea id="playground-vector-query" value={query} autoSize={{ minRows: 2 }}
      onChange={event => updateDraft({ query: event.target.value })} />
  </div>;
  const editor = <VectorDocumentEditor title={t(kind === "rerank" ? "vector.candidates" : "vector.library")}
    documents={documents}
    onAdd={doc => updateDraft({ documents: [...draft.documents, doc] })}
    onEdit={doc => updateDraft({ documents: draft.documents.map(item => item.id === doc.id ? doc : item) })}
    onRemove={id => updateDraft({ documents: draft.documents.filter(doc => doc.id !== id) })} />;
  const runLabel = t(mode === "output" ? "vector.run" : mode === "semantic" ? "vector.search" : "vector.rerankAction");
  const run = <Button type="primary" aria-label={runLabel} aria-busy={loading} loading={loading} disabled={!ready} onClick={() => void submit()}>{runLabel}</Button>;

  return <div className="playground-operation-page">
    <Space wrap className="playground-operation-toolbar">
      <RequestDrawer operation={operation} model={modelID}
        body={requestBody} description={mode === "semantic" ? t("vector.queryRequestHint") : undefined}
        onSend={raw => void submit(raw)} />
      <Segmented value={kind} options={[{ value: "embedding", label: t("vector.embedding") }, { value: "rerank", label: t("vector.rerank") }]}
        onChange={changeKind} />
      <Select className="playground-model-select" value={modelID || undefined} placeholder={t("vector.modelPlaceholder")}
        options={models.map(item => ({ value: item.id, label: item.label }))}
        onChange={value => { const next = new URLSearchParams(search); next.set("model", value); setSearch(next, { replace: true }); }} />
    </Space>
    {requested && !operation ? <UnsupportedModel modelID={requested} models={catalog.models} /> :
      !models.length ? <Empty description={t("vector.noModels")} /> : <>
        {kind === "embedding" && <div className="playground-operation-toolbar flex flex-wrap items-center gap-2">
          <span id="playground-vector-method">{t("vector.method")}</span>
          <Segmented aria-labelledby="playground-vector-method" value={embeddingMode} onChange={setEmbeddingMode}
            options={[{ value: "semantic", label: t("vector.semantic") }, { value: "output", label: t("vector.output") }]} />
        </div>}
        <div className="playground-operation-grid playground-vector-grid">
          <section>
            {mode === "output" && <>
              <Typography.Title level={5}><label htmlFor="playground-vector-input">{t("vector.input")}</label></Typography.Title>
              <Input.TextArea id="playground-vector-input" value={input} autoSize={{ minRows: 4 }}
                onChange={event => setInput(event.target.value)} />
            </>}
            {mode === "rerank" && queryField}
            {mode !== "output" && editor}
            {mode !== "semantic" && run}
          </section>
          <section>
            {mode === "semantic" && <>{queryField}{run}</>}
            <Typography.Title level={5}>{t(mode === "output" ? "vector.result" : mode === "rerank" ? "vector.rerankResult" : "vector.searchResult")}</Typography.Title>
            <div className="sr-only" role="status" aria-live="polite">
              {output && output.kind !== "json" && output.scores && t("vector.scoreCount", { count: output.scores.length })}
            </div>
            <div aria-busy={loading}><VectorResults output={output} /></div>
          </section>
        </div>
      </>}
  </div>;
}
