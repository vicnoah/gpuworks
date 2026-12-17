import { useEffect, useMemo, useRef, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { useTranslation } from "react-i18next";
import { invokeJSON } from "./api";
import DecisionAudioSection, {
  formatDeclaredMediaLabels,
  revokeAudioClipURL,
  type DecisionAudioClip,
} from "./DecisionAudioSection";
import { modelsForOperation, operationOf } from "./operations";
import RequestDrawer from "./RequestDrawer";
import SleepNotice from "./SleepNotice";
import UnsupportedModel from "./UnsupportedModel";
import type { PlaygroundCatalog, PlaygroundOperation } from "./types";
import EmptyState from "../../components/EmptyState";
import { Badge } from "../../components/ui/badge";
import { Button } from "../../components/ui/button";
import { Input } from "../../components/ui/input";
import { Textarea } from "../../components/ui/textarea";
import { formatBytes } from "../../format";
import type { InputField, MediaFormat } from "../../inferenceApi";
import { ConsoleIcon } from "../../ui-kit/consoleIcons";
import { FileUpload } from "../../ui-kit/FileUpload";
import { HelpTip } from "../../ui-kit/HelpTip";
import { Notice } from "../../ui-kit/Notice";
import { OptionSelect } from "../../ui-kit/OptionSelect";
import { Progress } from "../../ui-kit/Progress";
import { Segmented } from "../../ui-kit/Segmented";

// The System One wire format's question types (TypeSafe's protocol, which
// systemone.decide declares): they are vocabulary of the request, not a rule
// the page decides.
type QuestionType = "noul" | "choice" | "score";
const questionTypes: QuestionType[] = ["noul", "choice", "score"];

export interface QuestionDraft {
  key: string;
  name: string;
  type: QuestionType;
  instructions: string;
  // One option per line: "name: description" for choice, one level per line
  // (lowest first) for score; unused by noul.
  criteria: string;
  // Optional numeric mapping for score levels (e.g. "1, 2, 3, 4, 5").
  scoreValues?: string;
}

interface Answer {
  type?: string;
  probabilities?: Record<string, number>;
  confidence?: number;
  decision?: string;
  choice?: string;
  noul?: number;
  score?: number;
  mapped_score?: number;
  legend?: Record<string, string>;
}

interface DecisionResult {
  answers?: Record<string, Answer>;
  usage?: { input_tokens?: number };
}

let nextKey = 0;
const newKey = () => `q${++nextKey}`;
const newClipKey = () => `aud${++nextKey}`;

// draftsFromExample turns the server's example request (inferenceapi
// BuildExample) into editable rows, so the page starts with a request the
// model accepts.
export function draftsFromExample(questions: unknown): QuestionDraft[] {
  if (!questions || typeof questions !== "object") return [];
  return Object.entries(questions as Record<string, Record<string, unknown>>).map(([name, question]) => {
    const type = questionTypes.includes(question?.type as QuestionType) ? question.type as QuestionType : "noul";
    const criteria = question?.criteria;
    let text = "";
    if (Array.isArray(criteria)) text = criteria.map(String).join("\n");
    else if (criteria && typeof criteria === "object") text = Object.entries(criteria).map(([option, description]) => `${option}: ${description}`).join("\n");
    const rawScoreValues = question?.score_values;
    const scoreValues = Array.isArray(rawScoreValues) ? rawScoreValues.map(String).join(", ") : "";
    return { key: newKey(), name, type, instructions: String(question?.instructions ?? ""), criteria: text, scoreValues };
  });
}

// questionNameProblem says why the drafts cannot become a request: a question
// is keyed by its name, so an empty or repeated name would silently drop one.
export function questionNameProblem(drafts: QuestionDraft[]): "empty" | "duplicate" | undefined {
  const names = drafts.map((draft) => draft.name.trim());
  if (names.some((name) => !name)) return "empty";
  if (new Set(names).size !== names.length) return "duplicate";
  return undefined;
}

// criteriaProblem detects duplicate Choice option keys before Object.fromEntries
// would silently drop earlier options with the same name.
export function criteriaProblem(drafts: QuestionDraft[]): string | undefined {
  for (const draft of drafts) {
    if (draft.type !== "choice") continue;
    const seen = new Set<string>();
    const lines = draft.criteria.split("\n").map((line) => line.trim()).filter(Boolean);
    for (const line of lines) {
      const at = line.indexOf(":");
      const option = (at < 0 ? line : line.slice(0, at)).trim();
      if (!option) return ":";
      if (seen.has(option)) return option;
      seen.add(option);
    }
  }
  return undefined;
}

// syncAudioRoles applies server-declared count-based defaults to clips that the
// user has not manually customized, keeping explicit per-clip selections intact.
export function syncAudioRoles(clips: DecisionAudioClip[], rolesField?: InputField): DecisionAudioClip[] {
  const options = rolesField?.options;
  if (!options?.length) {
    return clips.map((clip) => (clip.role === undefined ? clip : { ...clip, role: undefined }));
  }
  const countDefaults = rolesField?.defaults_by_count?.[clips.length - 1];
  const fallback = options[0];
  return clips.map((clip, index) => {
    if (clip.roleCustomized && clip.role !== undefined && options.includes(clip.role)) {
      return clip;
    }
    const candidate = countDefaults?.[index];
    const nextRole = candidate !== undefined && options.includes(candidate) ? candidate : fallback;
    return clip.role === nextRole ? clip : { ...clip, role: nextRole };
  });
}

export function matchDeclaredMediaFormat(fileName: string, fileType: string, formats: MediaFormat[]): MediaFormat | undefined {
  const dot = fileName.lastIndexOf(".");
  const ext = dot >= 0 ? fileName.slice(dot).toLowerCase() : "";
  const mime = fileType.trim().toLowerCase();
  if (ext) {
    const byExt = formats.find((format) => (format.extensions ?? []).some((item) => item.toLowerCase() === ext));
    if (byExt) return byExt;
  }
  if (mime) {
    return formats.find((format) => format.mime.toLowerCase() === mime);
  }
  return undefined;
}

export function audioPreviewPlaceholder(clip: DecisionAudioClip, index: number): string {
  return `<audio_${index}: ${clip.name}, ${formatBytes(clip.sizeBytes)}>`;
}

function expandAudioPlaceholders(value: unknown, mapping: ReadonlyMap<string, string>): unknown {
  if (typeof value === "string") {
    return mapping.get(value) ?? value;
  }
  if (Array.isArray(value)) {
    return value.map((item) => expandAudioPlaceholders(item, mapping));
  }
  if (value && typeof value === "object") {
    return Object.fromEntries(
      Object.entries(value as Record<string, unknown>).map(([k, v]) => [k, expandAudioPlaceholders(v, mapping)]),
    );
  }
  return value;
}

// questionsBody is the wire form of the drafts.
export function questionsBody(drafts: QuestionDraft[]): Record<string, unknown> {
  const out: Record<string, unknown> = {};
  for (const draft of drafts) {
    const name = draft.name.trim();
    if (!name) continue;
    const question: Record<string, unknown> = { type: draft.type, instructions: draft.instructions };
    const lines = draft.criteria.split("\n").map((line) => line.trim()).filter(Boolean);
    if (draft.type === "score") {
      question.criteria = lines;
      const tokens = (draft.scoreValues ?? "").trim().split(/[\s,，]+/).filter(Boolean);
      if (tokens.length > 0) {
        question.score_values = tokens.map((token) => {
          const parsed = Number(token);
          return Number.isFinite(parsed) ? parsed : token;
        });
      }
    }
    if (draft.type === "choice") {
      question.criteria = Object.fromEntries(lines.map((line) => {
        const at = line.indexOf(":");
        const option = (at < 0 ? line : line.slice(0, at)).trim();
        const description = at < 0 ? "" : line.slice(at + 1).trim();
        // A line without a description sends the option name as its
        // description: runtimes reject an empty description, and the name is
        // what they use for a criteria list without descriptions.
        return [option, description || option];
      }));
    }
    out[name] = question;
  }
  return out;
}

export default function DecisionPage({ catalog }: { catalog: PlaygroundCatalog }) {
  const { t } = useTranslation("playground");
  const [search, setSearch] = useSearchParams();
  const models = useMemo(() => modelsForOperation(catalog.models, "systemone.decide"), [catalog.models]);
  const requested = search.get("model") || "";
  const modelID = requested || models[0]?.id || "";
  const model = models.find((item) => item.id === modelID);
  const operation = operationOf(model, "systemone.decide");
  const audioField = useMemo(() => operation?.inputs?.find((field) => field.name === "audios" && field.kind === "audio"), [operation?.inputs]);
  const audioRolesField = useMemo(() => operation?.inputs?.find((field) => field.name === "audio_roles" && field.kind === "select"), [operation?.inputs]);
  const acceptsImages = (model?.input_modalities || []).includes("image");
  const showAudio = Boolean(audioField) || (model?.input_modalities || []).includes("audio");
  const [stateFormat, setStateFormat] = useState<"text" | "json">("text");
  const [stateText, setStateText] = useState("");
  const [drafts, setDrafts] = useState<QuestionDraft[]>([]);
  const [images, setImages] = useState<{ name: string; dataURL: string }[]>([]);
  const [audios, setAudios] = useState<DecisionAudioClip[]>([]);
  const [pendingAudioReads, setPendingAudioReads] = useState(0);
  const pendingAudioReadsRef = useRef(0);
  const audiosRef = useRef<DecisionAudioClip[]>([]);
  const replaceAudios = (next: DecisionAudioClip[]) => {
    audiosRef.current = next;
    setAudios(next);
  };
  const mountedRef = useRef(true);
  const clipGenerationRef = useRef(0);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string>();
  const [result, setResult] = useState<DecisionResult>();
  const [elapsedMS, setElapsedMS] = useState<number>();
  // Each send gets a number; a reply to an older send (another model, a
  // request replaced meanwhile) is dropped.
  const sent = useRef(0);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      audiosRef.current.forEach(revokeAudioClipURL);
    };
  }, []);

  useEffect(() => {
    const next = new URLSearchParams(search);
    next.set("operation", "systemone.decide");
    if (modelID) next.set("model", modelID); else next.delete("model");
    if (next.toString() !== search.toString()) setSearch(next, { replace: true });
  }, [modelID, search, setSearch]);

  // Start from the server's example when the model or its example changes.
  // A refreshed catalog is a new object with the same content: keying on the
  // content keeps what the user has typed.
  const example = operation?.example?.request.body;
  const exampleKey = `${modelID}\n${JSON.stringify(example ?? null)}`;
  useEffect(() => {
    sent.current++;
    clipGenerationRef.current++;
    pendingAudioReadsRef.current = 0;
    setPendingAudioReads(0);
    setImages([]);
    audiosRef.current.forEach(revokeAudioClipURL);
    replaceAudios([]);
    setLoading(false);
    setElapsedMS(undefined);
    if (!example) return;
    const state = example.state;
    setStateFormat(typeof state === "string" ? "text" : "json");
    setStateText(typeof state === "string" ? state : JSON.stringify(state ?? "", null, 2));
    setDrafts(draftsFromExample(example.questions));
    setResult(undefined);
    setError(undefined);
  }, [exampleKey]);

  useEffect(() => {
    if (audiosRef.current.length) {
      replaceAudios(syncAudioRoles(audiosRef.current, audioRolesField));
    }
  }, [audioRolesField]);

  const buildBody = (
    format: "text" | "json",
    rawState: string,
    questionDrafts: QuestionDraft[],
    imageList: { name: string; dataURL: string }[],
    audioList: DecisionAudioClip[],
    useAudioPlaceholders = false,
  ): Record<string, unknown> => {
    const state = format === "json"
      ? (rawState.trim() === "" ? {} : JSON.parse(rawState) as unknown)
      : rawState;
    const out: Record<string, unknown> = { state, questions: questionsBody(questionDrafts) };
    if (acceptsImages && imageList.length) out.images = imageList.map((image) => image.dataURL);
    if (showAudio && audioList.length) {
      out[audioField?.name ?? "audios"] = useAudioPlaceholders
        ? audioList.map((clip, index) => audioPreviewPlaceholder(clip, index))
        : audioList.map((clip) => clip.dataURL);
      if (audioRolesField?.options?.length) {
        out[audioRolesField.name] = audioList.map((clip) => clip.role);
      }
    }
    return out;
  };

  const audioPlaceholderMap = useMemo(() => {
    const map = new Map<string, string>();
    audios.forEach((clip, index) => {
      map.set(audioPreviewPlaceholder(clip, index), clip.dataURL);
    });
    return map;
  }, [audios]);

  const preview = useMemo<Record<string, unknown>>(() => {
    try {
      return { model: modelID, ...buildBody(stateFormat, stateText, drafts, images, audios, true) };
    } catch {
      return { model: modelID };
    }
  }, [acceptsImages, audioField?.name, audioRolesField, audios, drafts, images, modelID, showAudio, stateFormat, stateText]);

  const send = async (op: PlaygroundOperation, request: Record<string, unknown>) => {
    const id = ++sent.current;
    const started = performance.now();
    setLoading(true); setError(undefined); setResult(undefined); setElapsedMS(undefined);
    try {
      const reply = await invokeJSON(op, modelID, request) as DecisionResult;
      if (id === sent.current) {
        setResult(reply);
        setElapsedMS(Math.round(performance.now() - started));
      }
    } catch (next) {
      if (id === sent.current) setError((next as Error).message);
    } finally {
      if (id === sent.current) setLoading(false);
    }
  };
  const submit = () => {
    if (!operation || loading) return;
    const problem = questionNameProblem(drafts);
    if (problem) { setError(t(`decision.names.${problem}`)); return; }
    const duplicateOption = criteriaProblem(drafts);
    if (duplicateOption) { setError(t("decision.names.duplicateOption", { option: duplicateOption })); return; }
    let request: Record<string, unknown>;
    try { request = buildBody(stateFormat, stateText, drafts, images, audios); } catch { setError(t("decision.invalidJSON")); return; }
    void send(operation, request);
  };
  const update = (key: string, patch: Partial<QuestionDraft>) => setDrafts((rows) => rows.map((row) => row.key === key ? { ...row, ...patch } : row));
  const addImage = (file: File | null) => {
    if (!file) return;
    const reader = new FileReader();
    reader.onload = () => setImages((current) => [...current, { name: file.name, dataURL: String(reader.result || "") }]);
    reader.onerror = () => setError(t("decision.imageReadFailed", { name: file.name }));
    reader.readAsDataURL(file);
  };
  const maxAudioItems = audioField?.max_items && audioField.max_items > 0 ? audioField.max_items : undefined;
  const addAudio = (file: File | null) => {
    if (!file) return;
    if (maxAudioItems !== undefined && audiosRef.current.length + pendingAudioReadsRef.current >= maxAudioItems) {
      setError(t("decision.audioLimitError", { max: maxAudioItems }));
      return;
    }
    if (audioField?.max_bytes && audioField.max_bytes > 0 && file.size > audioField.max_bytes) {
      setError(t("decision.audioTooLargeError", { name: file.name, max: formatBytes(audioField.max_bytes) }));
      return;
    }
    let canonicalMime: string | undefined;
    if (audioField?.formats?.length) {
      const matched = matchDeclaredMediaFormat(file.name, file.type || "", audioField.formats);
      if (!matched) {
        setError(t("decision.audioFormatError", { name: file.name, formats: formatDeclaredMediaLabels(audioField.formats) }));
        return;
      }
      canonicalMime = matched.mime;
    } else if (file.type && !file.type.toLowerCase().startsWith("audio/")) {
      setError(t("decision.audioUnrecognizedError", { name: file.name }));
      return;
    }

    const generation = clipGenerationRef.current;
    pendingAudioReadsRef.current += 1;
    setPendingAudioReads(pendingAudioReadsRef.current);
    const reader = new FileReader();
    reader.onload = () => {
      if (generation !== clipGenerationRef.current) return;
      pendingAudioReadsRef.current = Math.max(0, pendingAudioReadsRef.current - 1);
      if (!mountedRef.current) return;
      setPendingAudioReads(pendingAudioReadsRef.current);
      const rawResult = String(reader.result || "");
      const semi = rawResult.indexOf(";base64,");
      let dataURL: string;
      if (canonicalMime) {
        if (!rawResult.startsWith("data:") || semi < 0) {
          setError(t("decision.audioReadFailed", { name: file.name }));
          return;
        }
        dataURL = `data:${canonicalMime}${rawResult.slice(semi)}`;
      } else {
        if (!rawResult.startsWith("data:audio/") || semi < 0) {
          setError(t("decision.audioUnrecognizedError", { name: file.name }));
          return;
        }
        dataURL = rawResult;
      }
      setError(undefined);
      if (maxAudioItems !== undefined && audiosRef.current.length >= maxAudioItems) {
        return;
      }
      const objectURL = typeof URL.createObjectURL === "function" ? URL.createObjectURL(file) : dataURL;
      const next = syncAudioRoles([
        ...audiosRef.current,
        {
          key: newClipKey(),
          name: file.name,
          sizeBytes: file.size,
          dataURL,
          objectURL,
          role: undefined,
          roleCustomized: false,
        },
      ], audioRolesField);
      replaceAudios(next);
    };
    reader.onerror = () => {
      if (generation !== clipGenerationRef.current) return;
      pendingAudioReadsRef.current = Math.max(0, pendingAudioReadsRef.current - 1);
      if (mountedRef.current) {
        setPendingAudioReads(pendingAudioReadsRef.current);
        setError(t("decision.audioReadFailed", { name: file.name }));
      }
    };
    reader.readAsDataURL(file);
  };
  const updateAudioRole = (key: string, role: string) => {
    replaceAudios(syncAudioRoles(
      audiosRef.current.map((clip) => (clip.key === key ? { ...clip, role, roleCustomized: true } : clip)),
      audioRolesField,
    ));
  };
  const moveAudioUp = (index: number) => {
    if (index <= 0 || index >= audiosRef.current.length) return;
    const next = [...audiosRef.current];
    [next[index - 1], next[index]] = [next[index], next[index - 1]];
    replaceAudios(syncAudioRoles(next, audioRolesField));
  };
  const removeAudio = (key: string) => {
    const target = audiosRef.current.find((clip) => clip.key === key);
    if (target) revokeAudioClipURL(target);
    replaceAudios(syncAudioRoles(audiosRef.current.filter((clip) => clip.key !== key), audioRolesField));
  };
  const missingRequiredAudio = Boolean(audioField?.required) && audios.length === 0;
  const typeOptions = questionTypes.map((type) => ({ value: type, label: t(`decision.type.${type}`) }));
  const stateSection = (
    <div className="flex flex-col gap-2">
      <div className="flex items-center justify-between gap-2">
        <h5 className="text-fg-default font-medium">{t(showAudio ? "decision.stateOptional" : "decision.state")}</h5>
        <Segmented label={t("decision.stateFormat")} value={stateFormat} options={[{ value: "text", label: t("decision.stateText") }, { value: "json", label: "JSON" }]} onChange={(value) => setStateFormat(value as "text" | "json")} />
      </div>
      <Textarea
        aria-label={t("decision.state")}
        className={stateFormat === "json" ? "font-mono text-xs" : undefined}
        placeholder={t(stateFormat === "json" ? "decision.statePlaceholder.json" : showAudio ? "decision.statePlaceholder.audioText" : "decision.statePlaceholder.text")}
        value={stateText}
        onChange={(event) => setStateText(event.target.value)}
        rows={stateFormat === "json" ? 4 : 3}
      />
    </div>
  );

  return <div className="playground-operation-page">
    <div className="playground-operation-toolbar flex flex-wrap items-center gap-2">
      <RequestDrawer operation={operation} model={modelID} body={preview} onSend={(raw) => {
        if (!operation || loading) return;
        try {
          const parsed = JSON.parse(raw) as unknown;
          if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) throw new Error("not-object");
          const expanded = expandAudioPlaceholders(parsed, audioPlaceholderMap) as Record<string, unknown>;
          void send(operation, { ...expanded, model: modelID });
        } catch {
          setError(t("requestDrawer.invalidJSON"));
        }
      }} />
      <div className="playground-model-select"><OptionSelect aria-label={t("decision.model")} placeholder={t("decision.modelPlaceholder")} value={modelID || undefined} options={models.map((item) => ({ value: item.id, label: item.label }))} onChange={(value) => { const next = new URLSearchParams(search); next.set("model", value); setSearch(next, { replace: true }); }} /></div>
    </div>
    <SleepNotice model={model} className="playground-sleep-alert" />
    {requested && !operation ? <UnsupportedModel modelID={requested} models={catalog.models} /> : !models.length ? <EmptyState description={t("decision.noModels")} /> : <div className="playground-operation-grid">
      <section className="flex flex-col gap-3">
        {!showAudio && stateSection}
        {showAudio && <DecisionAudioSection clips={audios} pendingCount={pendingAudioReads} audioField={audioField} rolesField={audioRolesField} onAddFile={addAudio} onRoleChange={updateAudioRole} onMoveUp={moveAudioUp} onRemove={removeAudio} />}
        {acceptsImages && <div className="flex flex-col gap-2">
          <h5 className="text-fg-default font-medium">{t("decision.images")}</h5>
          <FileUpload aria-label={t("decision.addImages")} accept="image/png,image/jpeg,image/webp" value={null} onChange={addImage} />
          <div className="flex flex-wrap gap-2">{images.map((image, index) => <Badge key={`${image.name}-${index}`} color="gray">{image.name}<Button variant="ghost" size="xs" iconOnly aria-label={t("decision.removeImage", { name: image.name })} onClick={() => setImages((current) => current.filter((_, at) => at !== index))}><ConsoleIcon.close /></Button></Badge>)}</div>
        </div>}
        {showAudio && stateSection}
        <div className="flex items-center gap-1.5">
          <h5 className="text-fg-default font-medium">{t("decision.questions")}</h5>
          <HelpTip content={t("decision.questionsHelp")} label={t("decision.questionsHelpLabel")} />
        </div>
        {drafts.map((draft, index) => <div key={draft.key} className="flex flex-col gap-2 rounded-lg border border-border p-3">
          <div className="flex flex-wrap items-center gap-2">
            <Input className="w-40" aria-label={t("decision.questionName", { index: index + 1 })} placeholder={t("decision.questionNamePlaceholder")} value={draft.name} onChange={(event) => update(draft.key, { name: event.target.value })} />
            <div className="w-36"><OptionSelect aria-label={t("decision.questionType", { index: index + 1 })} value={draft.type} options={typeOptions} onChange={(type) => update(draft.key, { type: type as QuestionType })} /></div>
            <Button className="ml-auto" variant="ghost" size="sm" iconOnly aria-label={t("decision.removeQuestion", { index: index + 1 })} onClick={() => setDrafts((rows) => rows.filter((row) => row.key !== draft.key))}><ConsoleIcon.delete /></Button>
          </div>
          <Input aria-label={t("decision.instructions", { index: index + 1 })} placeholder={t(showAudio ? "decision.instructionsAudioPlaceholder" : "decision.instructionsPlaceholder")} value={draft.instructions} onChange={(event) => update(draft.key, { instructions: event.target.value })} />
          {draft.type !== "noul" && <Textarea aria-label={t("decision.criteria", { index: index + 1 })} placeholder={t(`decision.criteriaPlaceholder.${draft.type}`)} value={draft.criteria} onChange={(event) => update(draft.key, { criteria: event.target.value })} rows={3} />}
          {draft.type === "score" && <div className="flex flex-wrap items-center gap-2">
            <span className="text-label text-fg-muted">{t("decision.scoreValuesLabel")}</span>
            <Input className="min-w-40 flex-1" aria-label={t("decision.scoreValues", { index: index + 1 })} placeholder={t("decision.scoreValuesPlaceholder")} value={draft.scoreValues ?? ""} onChange={(event) => update(draft.key, { scoreValues: event.target.value })} />
          </div>}
        </div>)}
        <div className="flex gap-2">
          <Button variant="secondary" leadingIcon={ConsoleIcon.add} onClick={() => setDrafts((rows) => [...rows, { key: newKey(), name: `q${rows.length + 1}`, type: "noul", instructions: "", criteria: "", scoreValues: "" }])}>{t("decision.addQuestion")}</Button>
          <Button variant="primary" loading={loading} disabled={!drafts.length || missingRequiredAudio} onClick={submit}>{t("decision.run")}</Button>
        </div>
      </section>
      <section className="flex flex-col gap-3">
        <div className="flex items-center justify-between gap-2">
          <h5 className="text-fg-default font-medium">{t("decision.result")}</h5>
          {result && elapsedMS !== undefined && <span className="text-label text-fg-muted">{t("decision.elapsed", { ms: elapsedMS })}</span>}
        </div>
        {error && <Notice tone="danger" role="alert" title={t("decision.failed")}>{error}</Notice>}
        {result ? <DecisionAnswers result={result} /> : !error && <EmptyState compact description={t("decision.empty")} />}
      </section>
    </div>}
  </div>;
}

function DecisionAnswers({ result }: { result: DecisionResult }) {
  const { t } = useTranslation("playground");
  const percent = (value?: number) => Math.round((value ?? 0) * 1000) / 10;
  const label = (answer: Answer, option: string) => answer.legend?.[option] ? `${option} · ${answer.legend[option]}` : option;
  return <div className="flex flex-col gap-3">
    {Object.entries(result.answers || {}).map(([name, answer]) => {
      const probabilities = Object.entries(answer.probabilities || {}).sort((a, b) => b[1] - a[1]);
      // `choice` is the System One contract's answer; some models also send `decision`.
      const verdict = answer.decision ?? answer.choice;
      return <section key={name} aria-label={name} className="flex flex-col gap-2 rounded-lg border border-border p-3">
        <div className="flex flex-wrap items-center gap-2">
          <span className="text-fg-default font-medium">{name}</span>
          {answer.type && <Badge color="gray" size="sm">{t(`decision.type.${answer.type}`, { defaultValue: answer.type })}</Badge>}
          {verdict !== undefined && <Badge color="blue" size="sm">{t("decision.decision", { value: label(answer, verdict) })}</Badge>}
        </div>
        {answer.noul !== undefined && <span className="text-fg-default">{t("decision.yesProbability", { value: percent(answer.noul) })}</span>}
        {answer.mapped_score !== undefined ? (
          <div className="flex flex-wrap items-baseline gap-2">
            <span className="font-medium text-fg-default">{t("decision.mappedScore", { value: answer.mapped_score.toFixed(2) })}</span>
            {answer.score !== undefined && <span className="text-label text-fg-muted">{t("decision.expectedScoreNote", { value: answer.score.toFixed(2) })}</span>}
          </div>
        ) : (
          answer.score !== undefined && <span className="text-fg-default">{t("decision.expectedScore", { value: answer.score.toFixed(2) })}</span>
        )}
        {probabilities.map(([option, probability]) => <div key={option} className="flex flex-col gap-1">
          <div className="flex justify-between gap-2 text-fg-default"><span>{label(answer, option)}</span><span className="text-fg-muted">{percent(probability)}%</span></div>
          <Progress value={percent(probability)} label={t("decision.probabilityOf", { option })} />
        </div>)}
        {answer.confidence !== undefined && <span className="text-fg-muted">{t("decision.confidence", { value: percent(answer.confidence) })}</span>}
      </section>;
    })}
    {result.usage?.input_tokens !== undefined && <span className="text-fg-muted">{t("decision.inputTokens", { count: result.usage.input_tokens })}</span>}
    <details><summary className="cursor-pointer text-fg-muted">{t("decision.raw")}</summary><pre>{JSON.stringify(result, null, 2)}</pre></details>
  </div>;
}
