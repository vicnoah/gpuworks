import assert from "node:assert/strict";
import { afterEach, beforeEach, test } from "node:test";
import { createI18n } from "./helpers/dom.ts";
import React from "react";
import { installFleet } from "./helpers/fakeFleet.ts";
import { I18nextProvider } from "react-i18next";
import { list } from "./helpers/listPage.ts";

// GWKS-823: a directory whose path names no repository the catalog knows is
// registered under its own name, and the server may name the one catalog
// repository with that name. The dialog offers it and fills nothing in.
const { i18n, locale } = await createI18n(["models"]);
const models = locale.models;
const { cleanup, fireEvent, render, screen, waitFor } = await import("@testing-library/react");
const apiModule = await import("../src/api.ts");
const { RegisterModal } = await import("../src/pages/models/RegisterModelModal.tsx");

const api = apiModule.api;
const original = { storages: api.storages, registerLocalModel: api.registerLocalModel, previewLocalModel: api.previewLocalModel, imageVersions: api.imageVersions, nodesPage: api.nodesPage, nodes: api.nodes };
afterEach(() => { cleanup(); Object.assign(api, original) });
beforeEach(() => { installFleet(api as never, [{ uuid: "n1", hostname: "gpu3", gpu_count: 8, state: "online" }] as never); });

const storage = { id: 1, name: "default", type: "local", enabled: true, is_default: true, all_nodes: true, path: "/data", targets: [], nodes: { total: 1, ready: 1, problems: [] }, writable: true, model_count: 0, deployment_ids: [] };
// The answer of POST /models/local/preview for /opt/models/Qwen3-0.6B, as the server writes it.
const hint = { code: "LOCAL_MODEL_ID_FROM_DIRECTORY_NAME", params: { directory: "Qwen3-0.6B", repo: "Qwen/Qwen3-0.6B" }, message: "The model ID is the directory name Qwen3-0.6B, which no template recognizes." };
const hintText = "The model ID is the directory name Qwen3-0.6B, which no template recognizes. The template library has Qwen/Qwen3-0.6B; if this directory holds that model, change the model ID to it so deployments can recommend its templates.";

async function preview(answer: Record<string, unknown>) {
  api.storages = (async () => list([storage])) as never;
  api.imageVersions = (async () => list([])) as never;
  api.previewLocalModel = (async () => ({ node_uuid: "n1", path: "/opt/models/Qwen3-0.6B", source_id: "Qwen3-0.6B", name: "Qwen3-0.6B", weight_bytes: 1024, input_modalities: ["text"], ...answer })) as never;
  const bodies: unknown[] = [];
  api.registerLocalModel = (async (body: unknown) => { bodies.push(body); return {}; }) as never;
  render(<I18nextProvider i18n={i18n}><RegisterModal open onClose={() => {}} onDone={() => {}} /></I18nextProvider>);
  fireEvent.mouseDown(screen.getByRole("combobox", { name: models.column.source }));
  fireEvent.click(await screen.findByText(models.register.localPath));
  fireEvent.mouseDown(await screen.findByRole("combobox", { name: models.detail.node }));
  fireEvent.click(await screen.findByText("gpu3"));
  fireEvent.change(screen.getByPlaceholderText("/models/Qwen/Qwen3-8B"), { target: { value: "/opt/models/Qwen3-0.6B" } });
  fireEvent.click(screen.getByRole("button", { name: models.register.parsePreview }));
  await screen.findByRole("button", { name: models.register.confirm });
  return bodies;
}

function modelIDField() {
  return screen.getByRole("textbox", { name: models.register.modelID }) as HTMLInputElement;
}

test("the suggested repository is shown with the server's reason and not filled in", async () => {
  const bodies = await preview({ source_id_hint: hint });
  assert.ok(await screen.findByText(hintText));
  assert.equal(modelIDField().value, "Qwen3-0.6B", "the directory name stays until the person chooses");
  fireEvent.click(screen.getByRole("button", { name: models.register.confirm }));
  await waitFor(() => assert.equal(bodies.length, 1));
  assert.deepEqual(bodies[0], { node_uuid: "n1", path: "/opt/models/Qwen3-0.6B", source_id: "Qwen3-0.6B", name: "Qwen3-0.6B" });
});

test("choosing the suggestion sets the model ID, hides the notice and registers under it", async () => {
  const bodies = await preview({ source_id_hint: hint });
  fireEvent.click(await screen.findByRole("button", { name: "Use Qwen/Qwen3-0.6B" }));
  await waitFor(() => assert.equal(modelIDField().value, "Qwen/Qwen3-0.6B"));
  assert.equal(screen.queryByText(hintText), null);
  fireEvent.click(screen.getByRole("button", { name: models.register.confirm }));
  await waitFor(() => assert.equal(bodies.length, 1));
  assert.deepEqual(bodies[0], { node_uuid: "n1", path: "/opt/models/Qwen3-0.6B", source_id: "Qwen/Qwen3-0.6B", name: "Qwen3-0.6B" });
});

test("a preview without a hint shows no notice", async () => {
  await preview({ source_id: "Qwen/Qwen3-0.6B", name: "Qwen/Qwen3-0.6B" });
  assert.equal(modelIDField().value, "Qwen/Qwen3-0.6B");
  assert.equal(screen.queryByText(hintText), null);
  assert.equal(screen.queryByRole("button", { name: "Use Qwen/Qwen3-0.6B" }), null);
});

test("the notice reads in Chinese from the same code", async () => {
  const zh = await createI18n(["models"], "zh");
  api.storages = (async () => list([storage])) as never;
  api.imageVersions = (async () => list([])) as never;
  api.previewLocalModel = (async () => ({ node_uuid: "n1", path: "/opt/models/Qwen3-0.6B", source_id: "Qwen3-0.6B", name: "Qwen3-0.6B", weight_bytes: 1024, source_id_hint: hint })) as never;
  render(<I18nextProvider i18n={zh.i18n}><RegisterModal open onClose={() => {}} onDone={() => {}} /></I18nextProvider>);
  fireEvent.mouseDown(screen.getByRole("combobox", { name: zh.locale.models.column.source }));
  fireEvent.click(await screen.findByText(zh.locale.models.register.localPath));
  fireEvent.mouseDown(await screen.findByRole("combobox", { name: zh.locale.models.detail.node }));
  fireEvent.click(await screen.findByText("gpu3"));
  fireEvent.change(screen.getByPlaceholderText("/models/Qwen/Qwen3-8B"), { target: { value: "/opt/models/Qwen3-0.6B" } });
  fireEvent.click(screen.getByRole("button", { name: zh.locale.models.register.parsePreview }));
  assert.ok(await screen.findByText("模型 ID 取自目录名 Qwen3-0.6B，模板认不出它。模板库中有 Qwen/Qwen3-0.6B；如果这个目录就是该模型，请把模型 ID 改为它，部署时才会推荐对应模板。"));
  assert.ok(screen.getByRole("button", { name: "改为 Qwen/Qwen3-0.6B" }));
});
