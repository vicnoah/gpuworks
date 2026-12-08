import assert from "node:assert/strict";
import { afterEach, test } from "node:test";
import { chatCatalog, controllableSSE, dom, locale, originalFetch, renderChat, sendPrompt, serveStreams } from "./helpers/playgroundChat.tsx";
import type { ParameterDefinition, PlaygroundCatalog, PlaygroundModel } from "../src/pages/playground/types.ts";
import { catalogParameters, parametersForModelSwitch } from "../src/pages/playground/catalogParameters.ts";

const { cleanup, fireEvent, screen, waitFor } = await import("@testing-library/react");
const chat = locale.playground.chat as Record<string, string>;
const pane = locale.playground.pane as Record<string, string>;
const preview = locale.playground.preview as Record<string, string>;
const list = locale.playground.conversations as Record<string, string>;

Object.defineProperty(globalThis, "DOMParser", { value: dom.window.DOMParser, configurable: true });

afterEach(() => {
  cleanup();
  dom.window.sessionStorage.clear();
  dom.window.localStorage.clear();
  globalThis.fetch = originalFetch;
});

// As GET /api/v1/playground/models serves them (playground_dictionary.go).
const definitions: ParameterDefinition[] = [
  { name: "temperature", label: { en: "temperature" }, kind: "number", minimum: 0, maximum: 2, step: 0.05, default: 0.7 },
  { name: "top_p", label: { en: "top_p" }, kind: "number", minimum: 0, maximum: 1, step: 0.05, default: 0.9 },
  { name: "max_tokens", label: { en: "max_tokens" }, kind: "integer", minimum: 1, maximum: 32768, step: 1, default: 1024 },
  { name: "stop", label: { en: "stop" }, kind: "string", default: "" },
];
const plain = chatCatalog().models[0];
// What the Unlimited-SVG template declares for its chat operation.
const svgModel: PlaygroundModel = {
  ...plain, id: "svg-model", label: "svg-model", input_modalities: ["text", "image"],
  operations: [{ ...plain.operations[0], example_input: { message: "<image> SVG:" }, request_defaults: { temperature: 0, top_p: 1, max_tokens: 30000, repetition_penalty: 1 } }],
};
const catalog = (models: PlaygroundModel[]): PlaygroundCatalog => chatCatalog({ models, parameters: definitions });
const input = () => screen.getByRole("textbox", { name: chat.inputAria }) as HTMLTextAreaElement;

async function chooseModel(label: string) {
  const combobox = screen.getByRole("combobox", { name: pane.model });
  fireEvent.mouseDown(combobox.closest(".ant-select")!.querySelector(".ant-select-selector") as HTMLElement);
  let option: Element | undefined;
  await waitFor(() => {
    option = [...document.querySelectorAll(".ant-select-dropdown .ant-select-item-option")].find((element) => element.textContent === label);
    assert.ok(option, `option ${label}`);
  });
  fireEvent.click(option!);
}

test("a chat model's declared message and request defaults are what a new conversation starts from and sends", async () => {
  const stream = controllableSSE();
  const bodies = serveStreams([stream]);
  const user = await renderChat(catalog([svgModel, plain]));
  assert.equal(input().value, "<image> SVG:");
  await user.click(screen.getByRole("button", { name: new RegExp(chat.send) }));
  await waitFor(() => assert.equal(bodies.length, 1));
  const body = bodies[0];
  assert.deepEqual(body.messages, [{ role: "user", content: "<image> SVG:" }]);
  // Panel fields carry the panel's defaults; the rest rides in the extra parameters.
  assert.equal(body.temperature, 0);
  assert.equal(body.top_p, 1);
  assert.equal(body.max_tokens, 30000);
  assert.equal(body.repetition_penalty, 1);
  assert.equal("stop" in body, false, "a default the model does not declare stays off");
  stream.push("<svg/>");
  stream.end();
  await screen.findByText("<svg/>");
  // The conversation has a question now: the box stays empty for the next one.
  assert.equal(input().value, "");
  // A new conversation with the same model starts from the declared text again.
  await user.click(screen.getAllByRole("button", { name: new RegExp(list.new) })[0]);
  await waitFor(() => assert.equal(input().value, "<image> SVG:"));
});

test("switching models moves untouched text and sampling to the new model's and keeps what the user typed", async () => {
  const bodies = serveStreams([controllableSSE()]);
  const user = await renderChat(catalog([svgModel, plain]));
  assert.equal(input().value, "<image> SVG:");
  await chooseModel("chat-model");
  await waitFor(() => assert.equal(input().value, ""));
  await chooseModel("svg-model");
  await waitFor(() => assert.equal(input().value, "<image> SVG:"));
  await user.clear(input());
  await user.type(input(), "describe it");
  await chooseModel("chat-model");
  assert.equal(input().value, "describe it");
  await user.click(screen.getByRole("button", { name: new RegExp(chat.send) }));
  await waitFor(() => assert.equal(bodies.length, 1));
  // The SVG model's sampling does not follow the user to a model that declares none.
  assert.deepEqual(Object.keys(bodies[0]).sort(), ["messages", "model", "stream", "stream_options"]);
  assert.equal(bodies[0].model, "chat-model");
});

test("request defaults map onto the parameter panel when it can hold them and onto the extra parameters otherwise", () => {
  const state = catalogParameters(definitions, [], { temperature: 0, max_tokens: 40000, stop: ["</svg>"], top_k: 0 });
  assert.equal(state.enabled.temperature, true);
  assert.equal(state.values.temperature, 0);
  assert.equal(state.enabled.max_tokens, false, "above the panel's maximum");
  assert.equal(state.enabled.stop, false, "a list in a string field");
  assert.deepEqual(JSON.parse(state.extraJSON), { max_tokens: 40000, stop: ["</svg>"], top_k: 0 });
  assert.equal(catalogParameters(definitions, [], undefined).extraJSON, "");
});

test("a model switch keeps the user's parameters when neither model declares defaults, and the prompt, options and class always", () => {
  const tuned = { ...catalogParameters(definitions, []), systemPrompt: "be brief", priorityClass: "batch", streamOptions: { include_usage: false } };
  tuned.enabled.temperature = true;
  tuned.values.temperature = 1.3;
  assert.equal(parametersForModelSwitch(tuned, undefined, undefined, definitions, []), tuned);
  const toSVG = parametersForModelSwitch(tuned, undefined, { temperature: 0 }, definitions, []);
  assert.equal(toSVG.values.temperature, 0);
  assert.deepEqual([toSVG.systemPrompt, toSVG.priorityClass, toSVG.streamOptions], ["be brief", "batch", { include_usage: false }]);
  const back = parametersForModelSwitch(toSVG, { temperature: 0 }, undefined, definitions, []);
  assert.equal(back.enabled.temperature, false);
  assert.equal(back.values.temperature, 0.7);
});

test("a reply that is an SVG image can be previewed, and a reply cut off at its token limit says so", async () => {
  const svg = controllableSSE();
  const cut = controllableSSE();
  serveStreams([svg, cut]);
  const user = await renderChat(catalog([plain]));
  await sendPrompt(user, "draw");
  svg.push("<svg xmlns=\"http://www.w3.org/2000/svg\" viewBox=\"0 0 8 8\"><rect width=\"8\" height=\"8\"/></svg>");
  svg.frame({ choices: [{ delta: {}, finish_reason: "stop" }] });
  svg.end();
  await waitFor(() => assert.equal(screen.queryAllByRole("button", { name: preview.open }).length, 1));
  assert.equal(screen.queryByText(pane.truncated), null);
  await user.click(screen.getByRole("button", { name: preview.open }));
  await waitFor(() => assert.ok(screen.getByRole("dialog", { name: preview.titleSvg }).querySelector("iframe")));

  await sendPrompt(user, "draw more");
  cut.push("<svg><path d=\"M0 0");
  cut.frame({ choices: [{ delta: {}, finish_reason: "length" }] });
  cut.end();
  assert.ok(await screen.findByText(pane.truncated));
});
