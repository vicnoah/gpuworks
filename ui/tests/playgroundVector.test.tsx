import assert from "node:assert/strict";
import { afterEach, test } from "node:test";
import React from "react";
import { I18nextProvider } from "react-i18next";
import { createI18n, dom } from "./helpers/dom.ts";
import type { PlaygroundCatalog } from "../src/pages/playground/types.ts";
import vectorExamples from "../src/pages/playground/vectorExamples.json";
import { candidatesFrom, rerankScores, semanticScores, unitVectors } from "../src/pages/playground/vectorExperiments.ts";

Object.defineProperty(globalThis, "localStorage", { value: dom.window.localStorage, configurable: true });
const { i18n } = await createI18n(["playground"]);
const { locale: chinese } = await createI18n(["playground"], "zh");
for (const [key, values] of Object.entries(chinese)) i18n.addResourceBundle("zh", key, values);
const { MemoryRouter } = await import("react-router-dom");
const { act, cleanup, fireEvent, render, screen, waitFor } = await import("@testing-library/react");
const userEvent = (await import("@testing-library/user-event")).default;
const { default: VectorPage } = await import("../src/pages/playground/VectorPage.tsx");

const catalog: PlaygroundCatalog = {
  models: [{ id: "vector-model", label: "vector-model", capability: "embedding", sleeping: false, public_data_plane: true, operations: [
    { type: "openai.embeddings", endpoint: "/v1/embeddings", mode: "sync", renderer: "vector", response: "json", request_encodings: ["json"] },
    { type: "openai.rerank", endpoint: "/v1/rerank", mode: "sync", renderer: "rerank", response: "json", request_encodings: ["json"] },
  ] }], parameters: [], html_preview: { allow_network: false },
};
const originalFetch = globalThis.fetch;
afterEach(() => {
  cleanup();
  globalThis.fetch = originalFetch;
  dom.window.localStorage.clear();
});

function renderAt(component: React.ReactElement, path: string) {
  return render(<I18nextProvider i18n={i18n}><MemoryRouter initialEntries={[path]}>{component}</MemoryRouter></I18nextProvider>);
}

function jsonResponse(value: unknown, status = 200): Response {
  return Response.json(value, { status });
}

function scoreRows() {
  return screen.queryAllByRole("listitem", { hidden: true });
}

test("Vector search normalizes scores, keeps duplicate rows and only embeds edited documents again", async () => {
  const docs = candidatesFrom([
    { id: 17, text: "opposite" }, { id: 3, text: " " },
    { id: 5, text: " match\ntext " }, { id: 9, text: "match\ntext" },
  ]);
  const vectors: Record<string, number[]> = {
    "match\ntext": [2, 0], opposite: [-4, 0], orthogonal: [0, 3], question: [5, 0],
  };
  const calls: string[][] = [];
  const embed = async (texts: string[]) => {
    calls.push(texts);
    return { data: texts.map((text, index) => ({ index, embedding: vectors[text] })).reverse() };
  };
  const cache = new Map<string, number[]>();
  const scores = await semanticScores(docs, "question", cache, embed, "bad vectors");
  assert.deepEqual(scores, [
    { number: 3, text: "match\ntext", score: 1 }, { number: 4, text: "match\ntext", score: 1 },
    { number: 1, text: "opposite", score: -1 },
  ]);

  const edited = [{ number: 1, text: "orthogonal" }, docs[1]];
  assert.deepEqual(await semanticScores(edited, "question", cache, embed, "bad vectors"), [
    { number: 3, text: "match\ntext", score: 1 }, { number: 1, text: "orthogonal", score: 0 },
  ]);
  assert.deepEqual(calls, [["opposite", "match\ntext"], ["question"], ["orthogonal"], ["question"]]);
  assert.equal(cache.has("opposite"), false);
});

test("Vector search retries only unfinished batches and scores all documents", async () => {
  const docs = Array.from({ length: 70 }, (_, i) => ({ number: i + 1, text: String(i) }));
  const calls: string[][] = [];
  const cache = new Map<string, number[]>();
  const embed = async (texts: string[]) => {
    calls.push(texts);
    if (calls.length === 2) throw new Error("batch failed");
    return { data: texts.map((_, index) => ({ index, embedding: [1, 2] })).reverse() };
  };
  await assert.rejects(semanticScores(docs, "q", cache, embed, "bad vectors"), /batch failed/);
  assert.equal(cache.size, 32);
  const scores = await semanticScores(docs, "q", cache, embed, "bad vectors");
  assert.deepEqual(scores.map(row => row.number), docs.map(doc => doc.number));
  assert.deepEqual(calls.map(batch => batch.length), [32, 32, 32, 6, 1]);
  assert.deepEqual(calls[1], calls[2]);
  assert.deepEqual(calls[4], ["q"]);
});

test("Vector model selector lists only models that declare the active operation", async () => {
  const dual = catalog.models[0];
  const chatOnly: PlaygroundCatalog["models"][number] = { ...dual, id: "chat-only", label: "chat-only", capability: "chat",
    operations: [{ type: "openai.chat", endpoint: "/v1/chat/completions", mode: "stream", renderer: "chat", response: "sse", request_encodings: ["json"] }],
  };
  const models = [dual, chatOnly, ...dual.operations.map(op => ({ ...dual, id: op.type, label: op.type, operations: [op] }))];
  renderAt(<VectorPage catalog={{ ...catalog, models }} />, "/playground/vector");
  const user = userEvent.setup();
  async function options() {
    const select = screen.getByRole("combobox");
    await user.click(select);
    const labels = screen.getAllByRole("option").map(option => option.getAttribute("aria-label") || option.textContent);
    await user.keyboard("{Escape}");
    return labels;
  }
  assert.deepEqual(await options(), [dual.label, "openai.embeddings"]);
  await user.click(screen.getByRole("radio", { name: "Rerank" }).closest("label")!);
  assert.deepEqual(await options(), [dual.label, "openai.rerank"]);
});

test("Vector search rejects ambiguous batch indices and unusable vectors and refreshes a stale cache", async () => {
  assert.deepEqual(unitVectors({ data: [{ embedding: [0, 4] }] }, 1), [[0, 1]]);
  for (const index of [undefined, 0, -1, 0.5, 2]) {
    const data = [{ index: 0, embedding: [1] }, { index, embedding: [2] }];
    assert.equal(unitVectors({ data }, 2), undefined);
  }
  for (const embedding of [[], [0], [Infinity], [NaN], ["1"]]) {
    assert.equal(unitVectors({ data: [{ index: 0, embedding }] }, 1), undefined);
  }

  const cache = new Map([["persisted", [1, 0]]]);
  const docs = [{ number: 1, text: "persisted" }];
  const calls: string[][] = [];
  const embed = async (texts: string[]) => {
    calls.push(texts);
    return { data: texts.map((_, index) => ({ index, embedding: [0, 0, 1] })) };
  };
  await assert.rejects(semanticScores(docs, "question", cache, embed, "dimension mismatch"), /dimension mismatch/);
  assert.deepEqual(await semanticScores(docs, "question", cache, embed, "dimension mismatch"), [
    { number: 1, text: "persisted", score: 1 },
  ]);
  assert.deepEqual(calls, [["question"], ["persisted"], ["question"]]);
});

test("Vector rerank maps sparse top-n results to their original rows and rejects corrupt scores", () => {
  const docs = [{ number: 2, text: "A" }, { number: 4, text: "B" }, { number: 5, text: "C" }];
  const row = { index: 2, relevance_score: -1.25 };
  const results = [row, { index: 0, relevance_score: -1.25 }];
  assert.deepEqual(rerankScores({ results }, docs), [
    { number: 2, text: "A", score: -1.25 }, { number: 5, text: "C", score: -1.25 },
  ]);
  for (const invalid of [row, { ...row, index: -1 }, { ...row, index: 3 }, { ...row, index: 0.5 },
    { index: 0, relevance_score: Infinity }, { index: 0, relevance_score: "1" }]) {
    assert.equal(rerankScores({ results: [row, invalid] }, docs), undefined);
  }
});

test("Vector editor lets the user delete every document and resume with a single multiline document", async () => {
  renderAt(<VectorPage catalog={catalog} />, "/playground/vector?operation=openai.rerank&model=vector-model");
  const user = userEvent.setup();
  const add = screen.getByRole("button", { name: "Add document" });
  const run = screen.getByRole("button", { name: "Rank documents" }) as HTMLButtonElement;
  const list = document.querySelector(".playground-vector-list")!;
  const initialCount = list.querySelectorAll("textarea").length;
  for (let i = 0; i < initialCount; i++) {
    await user.click(screen.getByRole("button", { name: "Delete document 1" }));
  }
  assert.equal(list.querySelectorAll("textarea").length, 0);
  assert.equal(document.activeElement === add, true);
  assert.equal(run.disabled, true);
  await user.click(add);
  const first = screen.getByRole("textbox", { name: "Document 1" });
  assert.equal(document.activeElement === first, true);
  assert.equal(run.disabled, true);
  fireEvent.change(first, { target: { value: "first line\nsecond line" } });
  assert.equal(list.querySelectorAll("textarea").length, 1);
  assert.equal(run.disabled, false);
});

test("Vector examples provide a question and eight bilingual documents for each experiment", () => {
  for (const example of [vectorExamples.embedding, vectorExamples.rerank]) {
    const documents = Object.values(example.documents);
    assert.equal(documents.length, 8);
    for (const text of [example.query, ...documents]) {
      assert.match(text.zh, /\p{Script=Han}/u);
      assert.match(text.en, /[a-z]/i);
    }
  }
});

test("Vector Chinese semantic-search defaults use the password scenario independently of rerank", async () => {
  const previousLanguage = i18n.language;
  try {
    await act(async () => { await i18n.changeLanguage("zh"); });
    renderAt(<VectorPage catalog={catalog} />, "/playground/vector");
    const valueOf = (label: string) => (screen.getByRole("textbox", { name: label }) as HTMLTextAreaElement).value;
    const question = "问题（Query）";
    assert.equal(valueOf(question), "密码记不住了，怎么登录？");
    const fields = [...document.querySelectorAll<HTMLTextAreaElement>(".playground-vector-list textarea")];
    assert.equal(fields.length, 8);
    for (const field of fields) assert.doesNotMatch(field.value, /^\s*\d+[.、．]/);
    assert.equal(valueOf("文档 6"), "已经开出的发票如果抬头有误，可以在「发票记录」找到原票，选择「更正重开」，再填写正确名称。");
    await userEvent.setup().click(screen.getByRole("radio", { name: "重排" }).closest("label")!);
    assert.equal(valueOf(question), "发票上的公司名字写错了怎么办？");
    assert.match(valueOf("文档 1"), /^首次开具电子发票/);
  } finally {
    await act(async () => { await i18n.changeLanguage(previousLanguage); });
  }
});

test("Vector semantic search translates untouched fields and submits the visible documents after editing the list", async () => {
  const previousLanguage = i18n.language;
  const calls: string[][] = [];
  globalThis.fetch = (async (_url, init) => {
    const { input } = JSON.parse(String(init?.body)) as { input: string[] };
    calls.push(input);
    return jsonResponse({ data: input.map((_, index) => ({ index, embedding: [1] })) });
  }) as typeof fetch;
  try {
    await act(async () => { await i18n.changeLanguage("zh"); });
    renderAt(<VectorPage catalog={catalog} />, "/playground/vector");
    const user = userEvent.setup();
    const fields = () => Array.from(document.querySelectorAll<HTMLTextAreaElement>(".playground-vector-list textarea"));
    const edit = (number: number, value: string) => fireEvent.change(fields()[number - 1], { target: { value } });
    const initial = fields().map(field => field.value);
    edit(2, "第一行\n第二行");
    edit(3, "");
    await user.click(screen.getByRole("button", { name: "删除文档 4" }));
    await user.click(screen.getByRole("button", { name: "添加文档" }));
    edit(8, "自己的资料");

    await act(async () => { await i18n.changeLanguage("en"); });
    const example = vectorExamples.embedding;
    const visible = fields().map(field => field.value);
    assert.deepEqual(visible, [
      example.documents.resetPassword.en, "第一行\n第二行", "", example.documents.issueInvoice.en,
      example.documents.correctInvoice.en, example.documents.replaceItem.en, example.documents.refund.en, "自己的资料",
    ]);
    assert.equal((screen.getByRole("textbox", { name: "Query" }) as HTMLTextAreaElement).value, example.query.en);
    await user.click(screen.getByRole("button", { name: "Search" }));
    const scoreCount = () => scoreRows().length;
    await waitFor(() => assert.equal(scoreCount(), 7));
    assert.deepEqual(calls, [visible.filter(Boolean), [example.query.en]]);

    await act(async () => { await i18n.changeLanguage("zh"); });
    assert.deepEqual(fields().map(field => field.value), [initial[0], "第一行\n第二行", "", ...initial.slice(4), "自己的资料"]);
    assert.equal(scoreCount(), 0);
    assert.equal(calls.length, 2, "language changes wait for the next search");
  } finally {
    await act(async () => { await i18n.changeLanguage(previousLanguage); });
  }
});

test("Vector rerank preserves a custom question and discards an in-flight response when examples change language", async () => {
  const previousLanguage = i18n.language;
  const requests: { query: string; documents: string[] }[] = [];
  let finishFirst!: (response: Response) => void;
  let firstSignal: AbortSignal | null | undefined;
  const result = { results: [{ index: 0, relevance_score: 1 }] };
  globalThis.fetch = (async (_url, init) => {
    requests.push(JSON.parse(String(init?.body)));
    if (requests.length === 1) {
      firstSignal = init?.signal;
      return new Promise<Response>(resolve => { finishFirst = resolve; });
    }
    return jsonResponse(result);
  }) as typeof fetch;
  try {
    await act(async () => { await i18n.changeLanguage("zh"); });
    renderAt(<VectorPage catalog={catalog} />, "/playground/vector");
    await act(async () => { await i18n.changeLanguage("en"); });
    const user = userEvent.setup();
    await user.click(screen.getByRole("radio", { name: "Rerank" }).closest("label")!);
    const field = (name: string) => screen.getByRole("textbox", { name }) as HTMLTextAreaElement;
    assert.equal(field("Query").value, vectorExamples.rerank.query.en);
    fireEvent.change(field("Query"), { target: { value: "my question" } });
    await user.click(screen.getByRole("button", { name: "Rank documents" }));
    await act(async () => { await i18n.changeLanguage("zh"); });
    assert.equal(firstSignal?.aborted, true, "obsolete rerank request was cancelled");
    await act(async () => { finishFirst(jsonResponse(result)); });
    assert.equal(scoreRows().length, 0);
    assert.equal(requests.length, 1);
    assert.equal(field("问题（Query）").value, "my question");
    const documents = Object.values(vectorExamples.rerank.documents).map(text => text.zh);
    await user.click(screen.getByRole("button", { name: i18n.t("vector.rerankAction") }));
    await waitFor(() => assert.equal(scoreRows().length, 1));
    assert.deepEqual(requests[1].documents, documents);
    assert.equal(requests[1].query, "my question");
  } finally {
    await act(async () => { await i18n.changeLanguage(previousLanguage); });
  }
});

test("Vector semantic search uses independent documents, caches embeddings and shows every score", async () => {
  const calls: string[][] = [];
  globalThis.fetch = (async (_url, init) => {
    const { input } = JSON.parse(String(init?.body)) as { input: string[] };
    calls.push(input);
    return jsonResponse({ data: input.map((text, index) => ({
      index, embedding: text.includes("needle") ? [2, 0] : [0, 3],
    })).reverse() });
  }) as typeof fetch;
  renderAt(<VectorPage catalog={catalog} />, "/playground/vector");
  const user = userEvent.setup();
  const field = (name: string) => screen.getByRole("textbox", { name });
  const rows = () => scoreRows();
  const original = screen.getAllByRole("button", { name: /Delete document/ }).length;
  fireEvent.change(field("Document 1"), { target: { value: "" } });
  await user.click(screen.getByRole("button", { name: "Add document" }));
  fireEvent.change(field("Document " + (original + 1)), { target: { value: "needle\nsecond line" } });
  fireEvent.change(field("Query"), { target: { value: "first needle" } });
  await user.click(screen.getByRole("button", { name: "Search" }));
  await waitFor(() => assert.equal(rows().length, original));
  assert.equal(rows()[0].querySelector("p")?.textContent, "needle\nsecond line");
  assert.equal(rows()[0].querySelector("strong")?.textContent, "#1 · Document " + (original + 1));
  assert.equal(calls.length, 2);
  assert.equal(calls[0].includes("needle\nsecond line"), true);
  assert.deepEqual(calls[1], ["first needle"]);
  const more = document.querySelector<HTMLDetailsElement>(".playground-operation-grid details")!;
  assert.equal(more.open, false);
  assert.equal(more.querySelectorAll("li").length, original - 3);
  await user.click(more.querySelector("summary")!);
  assert.equal(more.open, true);
  await user.click(screen.getByRole("button", { name: "Delete document " + (original + 1) }));
  fireEvent.change(field("Query"), { target: { value: "another question" } });
  assert.equal(rows().length, 0);
  await user.click(screen.getByRole("button", { name: "Search" }));
  await waitFor(() => assert.equal(rows().length, original - 1));
  assert.deepEqual(calls.slice(2), [["another question"]]);
});

test("Vector output keeps the original request; rerank keeps the full response separate from all scores", async () => {
  const requests: Array<{ url: string; body: Record<string, unknown> }> = [];
  globalThis.fetch = (async (input, init) => {
    const body = JSON.parse(String(init?.body));
    requests.push({ url: String(input), body });
    if (String(input).endsWith("/v1/embeddings")) return jsonResponse({ data: [{ embedding: [0.1, 0.2] }] });
    return jsonResponse({ id: "original-id", extra: { field: 42 }, results: body.documents.map((_: string, index: number) =>
      ({ index, relevance_score: index - 2 })) });
  }) as typeof fetch;
  renderAt(<VectorPage catalog={catalog} />, "/playground/vector");
  const user = userEvent.setup();
  await user.click(screen.getByText("Vector output"));
  await user.click(screen.getByRole("button", { name: "Run" }));
  await screen.findByText(/0\.1/);
  assert.deepEqual(requests[0], { url: "/api/v1/playground/v1/embeddings", body: { model: "vector-model", input: "GPU inference" } });
  await user.click(screen.getByText("Rerank"));
  fireEvent.change(screen.getByRole("textbox", { name: "Document 2" }), { target: { value: "" } });
  fireEvent.change(screen.getByRole("textbox", { name: "Document 3" }), { target: { value: "line one\nline two" } });
  await user.click(screen.getByRole("button", { name: "Rank documents" }));
  const raw = (await screen.findByText("View original response (JSON)")).closest("details")!;
  assert.equal(raw.open, false);
  const { url, body } = requests[1];
  const docs = body.documents as string[];
  assert.equal(url, "/api/v1/playground/v1/rerank");
  assert.equal(body.model, "vector-model");
  assert.equal("top_n" in body, false);
  assert.equal(docs[1], "line one\nline two");
  const rows = scoreRows();
  assert.equal(rows.length, docs.length);
  assert.equal(rows[0].querySelector("p")?.textContent, docs.at(-1));
  await user.click(raw.querySelector("summary")!);
  assert.equal(raw.open, true);
  assert.equal(JSON.parse(raw.querySelector("pre")!.textContent!).extra.field, 42);
  await user.click(screen.getByRole("button", { name: "Request JSON" }));
  fireEvent.change(screen.getByRole("textbox", { name: "Raw request body" }), { target: {
    value: JSON.stringify({ model: "vector-model", query: "custom", documents: ["custom first", "custom second"], top_n: 2 }),
  } });
  await user.click(screen.getByRole("button", { name: "Send Request" }));
  await screen.findByText("custom second");
  assert.equal(scoreRows()[0]?.querySelector("p")?.textContent, "custom second");
});

test("Vector search discards a pending result after the question changes and recovers from malformed vectors", async () => {
  let resolveFirst!: (response: Response) => void;
  let calls = 0;
  globalThis.fetch = (async (_url, init) => {
    calls++;
    if (calls === 1) return new Promise<Response>(resolve => { resolveFirst = resolve; });
    if (calls === 2) return jsonResponse({ data: [] });
    const { input } = JSON.parse(String(init?.body)) as { input: string[] };
    return jsonResponse({ data: input.map((_, index) => ({ index, embedding: [1, 2] })) });
  }) as typeof fetch;
  renderAt(<VectorPage catalog={catalog} />, "/playground/vector");
  const user = userEvent.setup();
  const button = screen.getByRole("button", { name: "Search" });
  await user.click(button);
  fireEvent.change(screen.getByRole("textbox", { name: "Query" }), { target: { value: "new query" } });
  await act(async () => resolveFirst(jsonResponse({ data: [] })));
  assert.equal(scoreRows().length, 0);
  await user.click(button);
  await screen.findByText(/invalid or inconsistent vectors/);
  assert.equal(scoreRows().length, 0);
  await user.click(button);
  await waitFor(() => assert.ok(scoreRows().length > 3));
});

test("Vector rerank still exposes a nonstandard engine response without fabricating scores", async () => {
  const raw = { vendor_response: "no result indices", results: [{ relevance_score: 1 }] };
  globalThis.fetch = (async () => jsonResponse(raw)) as typeof fetch;
  renderAt(<VectorPage catalog={catalog} />, "/playground/vector?operation=openai.rerank&model=vector-model");
  const user = userEvent.setup();
  await user.click(screen.getByRole("button", { name: "Rank documents" }));
  await screen.findByText(/did not return a usable score/);
  const summary = screen.getByText("View original response (JSON)");
  assert.equal(summary.closest("details")?.open, false);
  await user.click(summary);
  assert.deepEqual(JSON.parse(summary.closest("details")!.querySelector("pre")!.textContent!), raw);
  assert.equal(scoreRows().length, 0);
});

test("Vector rerank handles SGLang's score array and rejects invalid indices and scores", () => {
  const docs = [{ number: 2, text: "A" }, { number: 5, text: "B" }];
  const one = { index: 1, score: 0.85, document: "B", meta_info: {} };
  assert.deepEqual(rerankScores([one, { index: 0, score: 0 }], docs), [
    { ...docs[1], score: 0.85 }, { ...docs[0], score: 0 },
  ]);
  for (const bad of [one, { index: 2, score: 0.1 }, { index: 0, score: "1" }, { index: 0, score: Infinity }]) {
    assert.equal(rerankScores([one, bad], docs), undefined);
  }
});

test("Vector request preview identifies the query and honors declared defaults in search and rerank", async () => {
  const model = catalog.models[0];
  const configured = { ...catalog, models: [{ ...model, operations: model.operations.map(op => ({
    ...op, request_defaults: op.type === "openai.rerank" ? { top_n: 1 } : { dimensions: 2 },
  })) }] };
  const bodies: Record<string, unknown>[] = [];
  globalThis.fetch = (async (_url, init) => {
    const body = JSON.parse(String(init?.body));
    bodies.push(body);
    return jsonResponse(body.documents ? [{ index: 1, score: 0.75 }] :
      { data: body.input.map((_: string, index: number) => ({ index, embedding: [1, 2] })) });
  }) as typeof fetch;
  renderAt(<VectorPage catalog={configured} />, "/playground/vector");
  const user = userEvent.setup();
  await user.click(screen.getByRole("button", { name: "Request JSON" }));
  await screen.findByText(i18n.t("vector.queryRequestHint"));
  const field = screen.getByRole("textbox", { name: "Raw request body" }) as HTMLTextAreaElement;
  const preview = JSON.parse(field.value);
  assert.deepEqual(preview, { model: model.id, input: [vectorExamples.embedding.query.en], dimensions: 2 });
  await user.click(screen.getByRole("button", { name: "Send Request" }));
  await waitFor(() => assert.equal(bodies.length, 1));
  assert.deepEqual(bodies[0], preview);
  await user.click(screen.getByRole("button", { name: "Search" }));
  await waitFor(() => assert.equal(scoreRows().length, 8));
  assert.equal(bodies[1].dimensions, 2);
  assert.deepEqual(bodies[2], preview);
  await user.click(screen.getByRole("radio", { name: "Rerank" }).closest("label")!);
  await user.click(screen.getByRole("button", { name: "Rank documents" }));
  await waitFor(() => assert.equal(scoreRows().length, 1));
  assert.equal(bodies[3].top_n, 1);
  assert.equal(scoreRows()[0].querySelector("p")?.textContent, vectorExamples.rerank.documents.changeAddress.en);
  assert.equal(screen.queryByText(i18n.t("vector.incomplete")) !== null, false);
});

test("Vector shows empty and loading states, handles an aborted fetch and recovers from HTTP errors", async () => {
  const view = renderAt(<VectorPage catalog={{ ...catalog, models: [] }} />, "/playground/vector");
  await screen.findByText(i18n.t("vector.noModels"));
  view.unmount();
  let aborted = false;
  let count = 0;
  globalThis.fetch = (async (_url, init) => {
    if (++count === 1) return new Promise<Response>((_, reject) => init?.signal?.addEventListener("abort", () => {
      aborted = true;
      reject(new DOMException("cancelled", "AbortError"));
    }));
    if (count === 2) return jsonResponse({ error: { message: "Ranker is unavailable" } }, 503);
    return jsonResponse([{ index: 0, score: 0.4 }]);
  }) as typeof fetch;
  renderAt(<VectorPage catalog={catalog} />, "/playground/vector?operation=openai.rerank");
  await screen.findByText(i18n.t("vector.empty"));
  const user = userEvent.setup();
  const run = screen.getByRole("button", { name: "Rank documents" });
  await user.click(run);
  assert.equal(run.getAttribute("aria-busy"), "true");
  fireEvent.change(screen.getByRole("textbox", { name: "Query" }), { target: { value: "updated query" } });
  await waitFor(() => assert.equal(run.getAttribute("aria-busy"), "false"));
  assert.equal(aborted, true);
  assert.equal(screen.queryByText("cancelled") !== null, false);
  await user.click(run);
  await screen.findByText(/Ranker is unavailable/);
  await user.click(run);
  await waitFor(() => assert.equal(scoreRows().length, 1));
});

test("Vector keyboard users can add and remove documents and name the embedding method", async () => {
  renderAt(<VectorPage catalog={catalog} />, "/playground/vector");
  assert.equal(screen.getByRole("radiogroup", { name: i18n.t("vector.method") }) !== null, true);
  const user = userEvent.setup();
  const add = screen.getByRole("button", { name: "Add document" });
  add.focus();
  await user.keyboard("{Enter}");
  assert.equal(document.activeElement === screen.getByRole("textbox", { name: "Document 9" }), true);
  await user.tab({ shift: true });
  assert.equal(document.activeElement === screen.getByRole("button", { name: "Delete document 9" }), true);
  await user.keyboard(" ");
  assert.equal(document.activeElement === screen.getByRole("textbox", { name: "Document 8" }), true);
});

test("Embedding modes follow the selected model's example and keep independent edits", async () => {
  const models = ["first", "second"].map(id => ({
    ...catalog.models[0], id, label: id, operations: [
      { ...catalog.models[0].operations[0], example_input: { input: `query: ${id}` } },
    ],
  }));
  renderAt(<VectorPage catalog={{ ...catalog, models }} />, "/playground/vector");
  const user = userEvent.setup();
  const field = (name: string) => screen.getByRole("textbox", { name }) as HTMLTextAreaElement;
  assert.equal(field("Query").value, "query: first");
  fireEvent.change(field("Query"), { target: { value: "My question" } });
  await user.click(screen.getByText("Vector output"));
  assert.equal(field("Input").value, "query: first");
  await user.click(screen.getByRole("combobox"));
  await user.click(await screen.findByText("second", { selector: ".ant-select-item-option-content" }));
  assert.equal(field("Input").value, "query: second");
  await user.click(screen.getByText("Semantic search"));
  assert.equal(field("Query").value, "My question");
});

test("The raw embedding sample follows the language until edited", async () => {
  renderAt(<VectorPage catalog={catalog} />, "/playground/vector");
  await userEvent.setup().click(screen.getByText("Vector output"));
  const input = screen.getByRole("textbox", { name: "Input" }) as HTMLTextAreaElement;
  assert.equal(input.value, vectorExamples.embedding.input.en);
  try {
    await act(async () => { await i18n.changeLanguage("zh"); });
    assert.equal(input.value, vectorExamples.embedding.input.zh);
    fireEvent.change(input, { target: { value: "" } });
    await act(async () => { await i18n.changeLanguage("en"); });
    assert.equal(input.value, "");
  } finally {
    await act(async () => { await i18n.changeLanguage("en"); });
  }
});
