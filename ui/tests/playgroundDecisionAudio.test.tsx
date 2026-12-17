import assert from "node:assert/strict";
import { afterEach, test } from "node:test";
import React from "react";
import { I18nextProvider } from "react-i18next";
import { MemoryRouter } from "react-router-dom";
import { createI18n, dom } from "./helpers/dom.ts";
import type { InputField } from "../src/inferenceApi.ts";
import type { PlaygroundCatalog, PlaygroundModel } from "../src/pages/playground/types.ts";

for (const name of ["File", "FileReader", "Blob", "FormData", "DOMException"] as const) {
  Object.defineProperty(globalThis, name, { value: dom.window[name], configurable: true });
}
Object.defineProperty(globalThis, "localStorage", { value: dom.window.localStorage, configurable: true });
Object.defineProperty(globalThis, "sessionStorage", { value: dom.window.sessionStorage, configurable: true });

const createdURLs: string[] = [];
const revokedURLs: string[] = [];
let blobCounter = 0;
Object.defineProperty(globalThis.URL, "createObjectURL", {
  configurable: true,
  value: () => {
    const url = `blob:audio-${++blobCounter}`;
    createdURLs.push(url);
    return url;
  },
});
Object.defineProperty(globalThis.URL, "revokeObjectURL", {
  configurable: true,
  value: (url: string) => { revokedURLs.push(url); },
});

const { i18n } = await createI18n(["playground"]);
const { cleanup, fireEvent, render, screen, waitFor } = await import("@testing-library/react");
const userEvent = (await import("@testing-library/user-event")).default;
const { chooseOption } = await import("./helpers/zeronSelect.ts");
const { Toaster } = await import("../src/components/ui/toast.tsx");
const {
  default: DecisionPage,
  criteriaProblem,
  draftsFromExample,
  questionsBody,
} = await import("../src/pages/playground/DecisionPage.tsx");

const originalFetch = globalThis.fetch;
const OriginalFileReader = globalThis.FileReader;

const jsonResponse = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

const jevDeclaredInputs: InputField[] = [
  {
    name: "audios",
    kind: "audio",
    encoding: "data_url",
    required: true,
    multiple: true,
    max_items: 2,
    max_bytes: 20 * 1024 * 1024,
    formats: [{ mime: "audio/wav", extensions: [".wav", ".wave"] }],
    label: { en: "Audio clips", zh: "音频" },
  },
  {
    name: "audio_roles",
    kind: "select",
    multiple: true,
    max_items: 2,
    options: ["input", "reference", "comparison"],
    defaults_by_count: [["input"], ["reference", "comparison"]],
    label: { en: "Audio roles", zh: "音频角色" },
  },
];

const makeDecisionModel = (
  id: string,
  inputModalities: string[],
  overrides: Partial<PlaygroundModel> = {},
  inputs: InputField[] | undefined = inputModalities.includes("audio") ? jevDeclaredInputs : [],
): PlaygroundModel => ({
  id,
  label: id,
  capability: "chat",
  input_modalities: inputModalities,
  sleeping: false,
  public_data_plane: true,
  operations: [{
    type: "systemone.decide",
    endpoint: "/v1/systemone",
    renderer: "decision",
    response: "json",
    mode: "sync",
    request_encodings: ["json"],
    inputs,
    example: {
      request: {
        method: "POST",
        endpoint: "/v1/systemone",
        content_type: "application/json",
        body: {
          model: id,
          state: "",
          questions: {
            audio_content: {
              type: "choice",
              instructions: "What type of sound is primarily heard in audio_0?",
              criteria: {
                speech: "Clear human speech",
                music: "Musical instrument or singing",
                noise: "Background or environmental noise",
              },
            },
            speech_quality: {
              type: "score",
              instructions: "Rate speech quality of audio_0.",
              criteria: ["Poor (1)", "Fair (3)", "Excellent (5)"],
              score_values: [1, 3, 5],
            },
          },
        },
      },
      curl: "",
      python: "",
    },
  }],
  ...overrides,
});

const renderDecision = (catalog: PlaygroundCatalog, path = "/playground/decision") =>
  render(
    <React.StrictMode>
      <I18nextProvider i18n={i18n}>
        <MemoryRouter initialEntries={[path]}>
          <Toaster />
          <DecisionPage catalog={catalog} />
        </MemoryRouter>
      </I18nextProvider>
    </React.StrictMode>,
  );

afterEach(() => {
  cleanup();
  createdURLs.length = 0;
  revokedURLs.length = 0;
  dom.window.localStorage.clear();
  dom.window.sessionStorage.clear();
  globalThis.fetch = originalFetch;
  Object.defineProperty(globalThis, "FileReader", { value: OriginalFileReader, configurable: true });
});

test("draftsFromExample, questionsBody, and criteriaProblem handle score_values and duplicate Choice options", () => {
  const drafts = draftsFromExample({
    mos: {
      type: "score",
      instructions: "Rate audio_0.",
      criteria: ["Bad", "Okay", "Good"],
      score_values: [1, 3, 5],
    },
    plain_score: {
      type: "score",
      instructions: "Plain rank.",
      criteria: ["Low", "High"],
    },
  });
  assert.equal(drafts[0].scoreValues, "1, 3, 5");
  assert.equal(drafts[1].scoreValues, "");
  const wire = questionsBody(drafts);
  assert.deepEqual(wire.mos, {
    type: "score",
    instructions: "Rate audio_0.",
    criteria: ["Bad", "Okay", "Good"],
    score_values: [1, 3, 5],
  });
  assert.deepEqual(wire.plain_score, {
    type: "score",
    instructions: "Plain rank.",
    criteria: ["Low", "High"],
  });

  const strayWire = questionsBody([{
    key: "k1",
    name: "q_stray",
    type: "score",
    instructions: "Rate.",
    criteria: "Low\nHigh",
    scoreValues: " , ， ",
  }, {
    key: "k2",
    name: "q_mixed",
    type: "score",
    instructions: "Rate.",
    criteria: "Low\nHigh",
    scoreValues: "1, bad",
  }]);
  assert.equal("score_values" in (strayWire.q_stray as Record<string, unknown>), false);
  assert.deepEqual((strayWire.q_mixed as Record<string, unknown>).score_values, [1, "bad"]);

  assert.equal(criteriaProblem([{
    key: "c1",
    name: "kind",
    type: "choice",
    instructions: "Pick.",
    criteria: "speech: A\nmusic: B\nspeech: Duplicate",
  }]), "speech");
  assert.equal(criteriaProblem([{
    key: "c_empty",
    name: "kind",
    type: "choice",
    instructions: "Pick.",
    criteria: ": Missing option name",
  }]), ":");
  assert.equal(criteriaProblem([{
    key: "c2",
    name: "kind",
    type: "choice",
    instructions: "Pick.",
    criteria: "speech: A\nmusic: B",
  }]), undefined);
  // Jev rejects an empty Choice description, and Intern-Decision would put
  // the empty string into its prompt: a line without one sends its name.
  assert.deepEqual(questionsBody([{
    key: "c3",
    name: "kind",
    type: "choice",
    instructions: "Pick.",
    criteria: "speech\nmusic:\nnoise: Background noise",
  }]).kind, {
    type: "choice",
    instructions: "Pick.",
    criteria: { speech: "speech", music: "music", noise: "Background noise" },
  });
});

test("Server-declared audio contract drives required state, 1<->2 clip role defaults, max_items limit, keyboard actions, and mapped_score", async () => {
  const bodies: Record<string, any>[] = [];
  globalThis.fetch = (async (_input: RequestInfo | URL, init?: RequestInit) => {
    bodies.push(JSON.parse(String(init?.body || "{}")));
    return jsonResponse({
      answers: {
        audio_content: {
          type: "choice",
          choice: "music",
          decision: "music",
          confidence: 0.958,
          probabilities: { speech: 0.021, music: 0.958, noise: 0.021 },
        },
        speech_quality: {
          type: "score",
          score: 1.85,
          mapped_score: 4.833,
          score_mapping: {
            values: { "0": 1, "1": 3, "2": 5 },
            formula: "mapped_score = sum(probabilities[i] * values[i])",
          },
          legend: { "0": "Poor (1)", "1": "Fair (3)", "2": "Excellent (5)" },
          probabilities: { "0": 0.01, "1": 0.13, "2": 0.86 },
          confidence: 0.86,
        },
      },
      usage: { input_tokens: 251, output_tokens: 2 },
    });
  }) as typeof fetch;

  const catalog: PlaygroundCatalog = {
    models: [
      makeDecisionModel("qwen-audio-3.1-jev", ["text", "audio"]),
      makeDecisionModel("intern-decision-4b", ["text", "image"]),
    ],
    parameters: [],
    html_preview: { allow_network: false },
  };
  renderDecision(catalog);
  const user = userEvent.setup();

  assert.equal(screen.queryByLabelText("Add images"), null);
  assert.ok(screen.getByText("Upload up to 2 WAV clip(s), mapped in order to audio_0, audio_1"));
  // The role help is built from the declared defaults_by_count, not a fixed sentence.
  await userEvent.setup().hover(screen.getByRole("button", { name: "Audio role help" }));
  assert.equal(
    (await screen.findByRole("tooltip")).textContent,
    "Unless you pick a role, each clip uses the model's default for the number of clips: 1 clip(s): input; 2 clip(s): reference / comparison",
  );
  assert.ok(screen.getByText("Upload an audio clip before running Decide"));
  const decideBtn = screen.getByRole("button", { name: "Decide" }) as HTMLButtonElement;
  assert.equal(decideBtn.disabled, true, "required audios disables Decide when empty");

  const audioInput = screen.getByLabelText("Add audio clips") as HTMLInputElement;
  assert.equal(audioInput.accept, "audio/wav,.wav,.wave");

  // 1st clip defaults to ["input"] and enables Decide.
  await user.upload(audioInput, new File([new Uint8Array([82, 73, 70, 70])], "ref.wav", { type: "audio/wav" }));
  assert.ok(await screen.findByText("ref.wav"));
  assert.equal(decideBtn.disabled, false);
  await user.click(decideBtn);
  await waitFor(() => assert.equal(bodies.length, 1));
  assert.deepEqual(bodies[0].audios, ["data:audio/wav;base64,UklGRg=="]);
  assert.deepEqual(bodies[0].audio_roles, ["input"]);
  assert.deepEqual(bodies[0].questions.speech_quality.score_values, [1, 3, 5]);
  assert.ok(await screen.findByText("Mapped score: 4.83"));
  assert.ok(screen.getByText("(Expected level: 1.85)"));

  // 2nd clip (with empty OS MIME) normalizes to audio/wav, automatically updates uncustomized roles to
  // ["reference", "comparison"], and disables the file picker at max_items=2.
  await user.upload(audioInput, new File([new Uint8Array([87, 65, 86, 69])], "cmp.wav", { type: "" }));
  assert.ok(await screen.findByText("cmp.wav"));
  assert.equal(audioInput.disabled, true, "reaching max_items=2 disables file upload");
  await user.click(decideBtn);
  await waitFor(() => assert.equal(bodies.length, 2));
  assert.deepEqual(bodies[1].audios, [
    "data:audio/wav;base64,UklGRg==",
    "data:audio/wav;base64,V0FWRQ==",
  ]);
  assert.deepEqual(bodies[1].audio_roles, ["reference", "comparison"]);

  // Pure keyboard Tab + Enter reorder while uncustomized keeps positional ["reference", "comparison"] defaults on swapped clips.
  const role1 = screen.getByRole("combobox", { name: "Role of audio_1" });
  const moveUpBtn = screen.getByRole("button", { name: "Move audio cmp.wav up" });
  role1.focus();
  await user.tab();
  assert.equal(document.activeElement, moveUpBtn, "Tab moves from role combobox to move-up button");
  await user.keyboard("{Enter}");
  await user.click(decideBtn);
  await waitFor(() => assert.equal(bodies.length, 3));
  assert.deepEqual(bodies[2].audios, [
    "data:audio/wav;base64,V0FWRQ==",
    "data:audio/wav;base64,UklGRg==",
  ]);
  assert.deepEqual(bodies[2].audio_roles, ["reference", "comparison"]);

  // Pure keyboard Tab + Space removal back to 1 clip revokes blob URL, re-enables upload, and reverts default role to ["input"].
  const revokedBefore = revokedURLs.length;
  const role0BeforeRemove = screen.getByRole("combobox", { name: "Role of audio_0" });
  const removeCmp = screen.getByRole("button", { name: "Remove audio cmp.wav" });
  role0BeforeRemove.focus();
  await user.tab();
  assert.equal(document.activeElement, removeCmp, "Tab moves from audio_0 role combobox to remove button");
  await user.keyboard(" ");
  await waitFor(() => assert.equal(screen.queryByText("cmp.wav"), null));
  assert.equal(revokedURLs.length, revokedBefore + 1);
  assert.equal(audioInput.disabled, false);
  await user.click(decideBtn);
  await waitFor(() => assert.equal(bodies.length, 4));
  assert.deepEqual(bodies[3].audio_roles, ["input"]);

  // Pure keyboard ArrowDown + Enter role customization on audio_0 persists when a 2nd clip is added, while the uncustomized 2nd clip takes its positional default.
  const role0 = screen.getByRole("combobox", { name: "Role of audio_0" });
  await chooseOption(role0, "comparison");
  await user.upload(audioInput, new File([new Uint8Array([87, 65, 86, 69])], "second.wav", { type: "audio/wav" }));
  assert.ok(await screen.findByText("second.wav"));
  await user.click(decideBtn);
  await waitFor(() => assert.equal(bodies.length, 5));
  assert.deepEqual(bodies[4].audio_roles, ["comparison", "comparison"]);

  // Switching to text+image model revokes every created audio blob URL 1:1 even under React.StrictMode.
  assert.equal(createdURLs.length, 3, "StrictMode creates exactly 1 blob URL per uploaded clip");
  await user.click(screen.getByRole("combobox", { name: "System One model" }));
  await user.click(await screen.findByRole("option", { name: "intern-decision-4b" }));
  await waitFor(() => assert.equal(screen.queryByLabelText("Add audio clips"), null));
  assert.ok(screen.getByLabelText("Add images"));
  assert.deepEqual([...revokedURLs].sort(), [...createdURLs].sort(), "every allocated blob URL was revoked exactly once");
});

test("Pre-read size/format validation, concurrent FileReader limit race, FileReader error, duplicate Choice option, and runtime errors", async () => {
  let readCalls = 0;
  const pendingReaders: Array<{ onload: (() => void) | null; onerror: (() => void) | null; result: string }> = [];
  let manualReaderMode = false;
  let forceErrorMode = false;

  class ControlledFileReader {
    result = "";
    onload: (() => void) | null = null;
    onerror: (() => void) | null = null;
    readAsDataURL(file: File) {
      readCalls++;
      if (forceErrorMode) {
        queueMicrotask(() => this.onerror?.());
        return;
      }
      if (manualReaderMode) {
        this.result = `data:${file.type || "audio/wav"};base64,UklGRg==`;
        pendingReaders.push(this);
        return;
      }
      const orig = new OriginalFileReader();
      orig.onload = () => {
        this.result = String(orig.result || "");
        this.onload?.();
      };
      orig.onerror = () => this.onerror?.();
      orig.readAsDataURL(file);
    }
  }
  Object.defineProperty(globalThis, "FileReader", { value: ControlledFileReader, configurable: true });

  let nextErrorMessage = "Failed to decode audio: not a RIFF/WAVE file (unsupported_audio)";
  globalThis.fetch = (async () => jsonResponse({ error: { message: nextErrorMessage, code: "unsupported_audio" } }, 400)) as typeof fetch;

  const catalog: PlaygroundCatalog = {
    models: [makeDecisionModel("qwen-audio-3.1-jev", ["text", "audio"])],
    parameters: [],
    html_preview: { allow_network: false },
  };
  renderDecision(catalog);
  const user = userEvent.setup({ applyAccept: false });
  const audioInput = screen.getByLabelText("Add audio clips") as HTMLInputElement;

  // 1. Oversized file (> 20 MiB) is rejected before FileReader.readAsDataURL runs.
  const bigFile = new File([new Uint8Array(16)], "huge.wav", { type: "audio/wav" });
  Object.defineProperty(bigFile, "size", { value: 21 * 1024 * 1024 });
  await user.upload(audioInput, bigFile);
  assert.ok(await screen.findByText(/huge\.wav exceeds the 20\.0 MiB per-clip limit/));
  assert.equal(readCalls, 0, "oversized file never reaches FileReader");

  // 2. Unsupported format (.mp3 and unknown empty-MIME file) is rejected before FileReader.
  await user.upload(audioInput, new File([new Uint8Array([1, 2])], "song.mp3", { type: "audio/mpeg" }));
  assert.ok(await screen.findByText(/song\.mp3 is not supported; accepted format\(s\): WAV/));
  assert.equal(readCalls, 0, "MP3 never reaches FileReader");

  await user.upload(audioInput, new File([new Uint8Array([1, 2])], "rawblob", { type: "" }));
  assert.ok(await screen.findByText(/rawblob is not supported; accepted format\(s\): WAV/));
  assert.equal(readCalls, 0);

  // 3. FileReader.onerror reports localized read error.
  forceErrorMode = true;
  await user.upload(audioInput, new File([new Uint8Array([1, 2])], "broken.wav", { type: "audio/wav" }));
  assert.ok(await screen.findByText("Could not read audio broken.wav"));
  forceErrorMode = false;

  // 4. Concurrent FileReader race (R6): 2 in-flight reads immediately lock max_items=2 and reject a 3rd file.
  manualReaderMode = true;
  await user.upload(audioInput, new File([new Uint8Array([1])], "a.wav", { type: "audio/wav" }));
  await user.upload(audioInput, new File([new Uint8Array([2])], "b.wav", { type: "audio/wav" }));
  assert.equal(pendingReaders.length, 2);
  assert.equal(audioInput.disabled, true, "2 pending reads disable upload button immediately");
  fireEvent.change(audioInput, { target: { files: [new File([new Uint8Array([3])], "c.wav", { type: "audio/wav" })] } });
  assert.ok(await screen.findByText("At most 2 audio clip(s) can be added"));
  assert.equal(pendingReaders.length, 2, "3rd concurrent file is blocked before FileReader");

  pendingReaders[0].onload?.();
  pendingReaders[1].onload?.();
  manualReaderMode = false;
  assert.ok(await screen.findByText("a.wav"));
  assert.ok(await screen.findByText("b.wav"));

  // 5. Duplicate Choice option key blocks submit (R12).
  const choiceCriteria = screen.getByRole("textbox", { name: "Options for question 1" });
  await user.clear(choiceCriteria);
  await user.type(choiceCriteria, "music: First\nmusic: Duplicate");
  await user.click(screen.getByRole("button", { name: "Decide" }));
  assert.ok(await screen.findByText("Duplicate choice option key: music"));

  // 6. Runtime 400 unsupported_audio and context_length_exceeded surface verbatim.
  await user.clear(choiceCriteria);
  await user.type(choiceCriteria, "speech: Speech\nmusic: Music");
  await user.click(screen.getByRole("button", { name: "Decide" }));
  assert.ok(await screen.findByText(/not a RIFF\/WAVE file/));

  nextErrorMessage = "Input sequence length 5120 exceeds max_length 4096 (context_length_exceeded)";
  await user.click(screen.getByRole("button", { name: "Decide" }));
  assert.ok(await screen.findByText(/exceeds max_length 4096/));
});

test("Legacy undeclared audio model (R4), RequestDrawer placeholder expansion (R7/#9), and SleepNotice (#8)", async () => {
  const bodies: Record<string, any>[] = [];
  globalThis.fetch = (async (_input: RequestInfo | URL, init?: RequestInit) => {
    bodies.push(JSON.parse(String(init?.body || "{}")));
    return jsonResponse({ answers: {}, usage: { input_tokens: 12 } });
  }) as typeof fetch;

  // Legacy Jev model persisted before operation.inputs was added (inputs: []).
  const legacyAudioModel = makeDecisionModel("legacy-jev", ["text", "audio"], { sleeping: true, wakes_on_request: false }, []);

  const catalog: PlaygroundCatalog = {
    models: [legacyAudioModel],
    parameters: [],
    html_preview: { allow_network: false },
  };
  renderDecision(catalog);
  const user = userEvent.setup({ applyAccept: false });

  // Audio clips section precedes State (optional), SleepNotice renders, and Decide is NOT frontend-disabled for sleep (#8).
  const audioHeading = screen.getByRole("heading", { name: "Audio clips" });
  const optionalStateHeading = screen.getByRole("heading", { name: "State (optional)" });
  assert.ok(Boolean(audioHeading.compareDocumentPosition(optionalStateHeading) & dom.window.Node.DOCUMENT_POSITION_FOLLOWING));
  assert.ok(await screen.findByRole("alert"));
  assert.equal((screen.getByRole("button", { name: "Decide" }) as HTMLButtonElement).disabled, false);

  // Legacy model without audio_roles declaration hides role dropdown and omits audio_roles, and rejects non-audio empty-MIME files.
  const audioInput = screen.getByLabelText("Add audio clips");
  await user.upload(audioInput, new File([new Uint8Array([1, 2])], "mystery.bin", { type: "" }));
  assert.ok(await screen.findByText("Could not recognize the audio format of mystery.bin"));

  await user.upload(audioInput, new File([new Uint8Array([82, 73, 70, 70])], "sample.wav", { type: "audio/wav" }));
  await screen.findByText("sample.wav");
  assert.equal(screen.queryByRole("combobox", { name: "Role of audio_0" }), null, "no hardcoded role dropdown when server omits audio_roles");

  // Empty JSON state serializes as {}.
  await user.click(screen.getByRole("tab", { name: "JSON" }));
  await user.click(screen.getByRole("button", { name: "Decide" }));
  await waitFor(() => assert.equal(bodies.length, 1));
  assert.deepEqual(bodies[0].state, {});
  assert.deepEqual(bodies[0].audios, ["data:audio/wav;base64,UklGRg=="]);
  assert.equal("audio_roles" in bodies[0], false);

  // RequestDrawer shows compact <audio_0: ...> placeholder (R7), expands it back to dataURL on Send Request, and uses requestDrawer.presetSaveFailed (#9).
  await user.click(screen.getByRole("button", { name: "Request JSON" }));
  assert.ok(await screen.findByText("Full Request JSON"));
  const rawBody = screen.getByRole("textbox", { name: "Raw request body" }) as HTMLTextAreaElement;
  const parsedDrawer = JSON.parse(rawBody.value);
  assert.deepEqual(parsedDrawer.audios, ["<audio_0: sample.wav, 4 B>"]);

  Object.defineProperty(globalThis, "localStorage", {
    configurable: true,
    value: {
      getItem: (k: string) => dom.window.localStorage.getItem(k),
      setItem: () => { throw new Error("QuotaExceededError"); },
    },
  });
  try {
    await user.click(screen.getByRole("button", { name: "Save preset" }));
    assert.ok(await screen.findByText("Request is too large or browser storage is unavailable to save as a preset"));
  } finally {
    Object.defineProperty(globalThis, "localStorage", { value: dom.window.localStorage, configurable: true });
  }

  await user.clear(rawBody);
  await user.paste(JSON.stringify({ ...parsedDrawer, model: "stale-other-model" }));
  await user.click(screen.getByRole("button", { name: "Send Request" }));
  await waitFor(() => assert.equal(bodies.length, 2));
  // The drawer closes with a motion and, when it ends, hands focus back to
  // the button that opened it. Until then its mask covers the page, so a
  // user cannot reach the State box yet; a test that types meanwhile loses
  // the keys typed after focus moves back.
  await waitFor(() => assert.ok(
    dom.window.document.activeElement === screen.getByRole("button", { name: "Request JSON" }),
    "the closed drawer hands focus back to Request JSON",
  ));
  assert.equal(bodies[1].model, "legacy-jev");
  assert.deepEqual(bodies[1].audios, ["data:audio/wav;base64,UklGRg=="], "unmodified placeholder expands back to original data URL");
});

test("switching models preserves subsequent state edits across Text and JSON", async () => {
  const textModel = makeDecisionModel("intern-decision-4b", ["text", "image"]);
  textModel.operations[0].example!.request.body.state = "42";
  renderDecision({
    models: [makeDecisionModel("legacy-jev", ["text", "audio"]), textModel],
    parameters: [],
    html_preview: { allow_network: false },
  });
  const user = userEvent.setup();
  await chooseOption(screen.getByRole("combobox", { name: "System One model" }), textModel.id);
  const textStateBox = await screen.findByRole("textbox", { name: "State" }) as HTMLTextAreaElement;
  assert.equal(textStateBox.value, "42");
  await user.click(screen.getByRole("tab", { name: "JSON" }));
  assert.equal(textStateBox.value, "42", "Text -> JSON preserves raw input without wrapping into {text: ...}");
  await user.clear(textStateBox);
  await user.type(textStateBox, "Plain sentence");
  assert.equal(textStateBox.value, "Plain sentence");
  await user.click(screen.getByRole("tab", { name: "Text" }));
  assert.equal(textStateBox.value, "Plain sentence");
  await user.click(screen.getByRole("tab", { name: "JSON" }));
  assert.equal(textStateBox.value, "Plain sentence");
});
