import assert from "node:assert/strict";
import { afterEach, beforeEach, test } from "node:test";
import { createI18n } from "./helpers/dom.ts";
import React from "react";
import { installFleet } from "./helpers/fakeFleet.ts";
import { I18nextProvider } from "react-i18next";
import { list } from "./helpers/listPage.ts";

const { i18n, locale } = await createI18n(["models", "storage"]);
const models = locale.models;
const { cleanup, fireEvent, render, screen, waitFor } = await import("@testing-library/react");
const apiModule = await import("../src/api.ts");
const { RegisterPathModal } = await import("../src/pages/ModelsPageParts.tsx");
const { FeedbackHost, message: feedback } = await import("../src/ui-kit/feedback");
const { APIError } = await import("../src/apiError.ts");
const { message } = await import("antd");
const { RegisterModal } = await import("../src/pages/models/RegisterModelModal.tsx");
const { default: RegisterStorageModelModal } = await import("../src/pages/storage/RegisterStorageModelModal.tsx");

const api = apiModule.api;
const original = { importStorage: api.importStorage, storages: api.storages, registerModelPath: api.registerModelPath, registerLocalModel: api.registerLocalModel, previewLocalModel: api.previewLocalModel, imageVersions: api.imageVersions, nodesPage: api.nodesPage, nodes: api.nodes };
// The dialogs search nodes on the server (NodePicker); the fake answers as GET /nodes?page=… does,
// and refuses a request for the whole fleet.
afterEach(() => { cleanup(); feedback.destroy(); Object.assign(api, original) });

function storage(over: Record<string, unknown>) {
  return { id: 1, name: "default", type: "local", enabled: true, is_default: true, all_nodes: true, path: "/data", targets: [], nodes: { total: 1, ready: 1, problems: [] }, writable: true, model_count: 0, deployment_ids: [], ...over };
}
const oneLocal = [storage({}), storage({ id: 3, name: "archive", type: "nfs", is_default: false }), storage({ id: 2, name: "off", is_default: false, enabled: false })];
const nodes = [{ uuid: "n1", hostname: "gpu3", gpu_count: 8, state: "online" }] as never[];
const model = { id: 9, source: "modelscope", source_id: "Qwen/Qwen3-8B", name: "Qwen3-8B" } as never;

async function fillPath(path = "/models/qwen") {
  fireEvent.mouseDown(screen.getAllByRole("combobox").at(-1)!); // the node select has only a placeholder
  fireEvent.click(await screen.findByText(/gpu3/));
  fireEvent.change(screen.getByPlaceholderText("/models/Qwen/Qwen3-8B"), { target: { value: path } });
}
function renderPath() {
  return render(<I18nextProvider i18n={i18n}><FeedbackHost /><RegisterPathModal model={model} onClose={() => {}} onDone={() => {}} /></I18nextProvider>);
}

beforeEach(() => { installFleet(api as never, nodes as never); });

async function registerLocal(storages: unknown[]) {
  api.storages = (async () => list(storages)) as never;
  api.imageVersions = (async () => list([])) as never;
  api.previewLocalModel = (async () => ({ node_uuid: "n1", path: "/models/qwen", source_id: "local/qwen", name: "qwen", weight_bytes: 1024, input_modalities: ["text"] })) as never;
  const bodies: unknown[] = [];
  api.registerLocalModel = (async (body: unknown) => { bodies.push(body); return {}; }) as never;
  render(<I18nextProvider i18n={i18n}><FeedbackHost /><RegisterModal open onClose={() => {}} onDone={() => {}} /></I18nextProvider>);
  fireEvent.mouseDown(screen.getByRole("combobox", { name: models.column.source }));
  fireEvent.click(await screen.findByText(models.register.localPath));
  return bodies;
}

// What the server answers (internal/server/api/model_dir_admission.go): a
// refusal lists every finding, a forced registration what it went past.
const unverified = { check: "unverified_component", status: "warn", path: "text_encoder" } as const;
const refusal = (forceable = true) => new APIError("MODEL_DIRECTORY_REJECTED", {
  forceable, findings: forceable ? [{ ...unverified, status: "fail" }] : [{ check: "empty_model_directory", status: "fail" }],
}, "rejected", 400);
const unverifiedText = `text_encoder: ${locale.storage.scan.metadataIssue.unverified_component}`;
const forceOption = () => screen.queryByRole("checkbox", { name: models.register.forceDirectory });
const submit = (label: string) => fireEvent.click(screen.getByRole("button", { name: new RegExp(`${label}$`) }));

test("local force survives a refused preview and shows what it went past", async () => {
  const bodies = await registerLocal(oneLocal);
  assert.ok(forceOption() === null, "force hidden before preview");
  api.previewLocalModel = (async () => { throw refusal(); }) as never;
  api.registerLocalModel = (async (body: unknown) => { bodies.push(body); return { registration_findings: [unverified] }; }) as never;
  await fillPath("/models/custom");
  fireEvent.click(screen.getByRole("button", { name: models.register.parsePreview }));
  await screen.findAllByText(new RegExp(`${unverifiedText} \\[${models.register.findingBlocking}\\]`));
  assert.equal(bodies.length, 0);
  fireEvent.click(screen.getByRole("checkbox", { name: models.register.forceDirectory }));
  fireEvent.click(screen.getByRole("button", { name: new RegExp(`${models.register.forceConfirm}$`) }));
  await waitFor(() => assert.equal(bodies.length, 1));
  assert.equal((bodies[0] as { force: boolean }).force, true);
  await screen.findAllByText((text) => text.includes(`- ${unverifiedText}`) && !text.includes(models.register.findingBlocking));
});

test("changing a local path clears force and stale diagnostics", async () => {
  await registerLocal(oneLocal);
  api.previewLocalModel = async () => { throw refusal(); };
  await fillPath("/models/a");
  submit(models.register.parsePreview);
  fireEvent.click(await screen.findByRole("checkbox", { name: models.register.forceDirectory }));
  const path = screen.getByPlaceholderText("/models/Qwen/Qwen3-8B");
  fireEvent.change(path, { target: { value: "/models/b" } });
  assert.ok(forceOption() === null, "force hidden for the new path");
  assert.ok(screen.queryByText(models.register.inspectionWarning) === null, "old findings cleared");
});

test("an existing model path sends force and shows what it went past", async () => {
  api.storages = (async () => list(oneLocal)) as never;
  const calls: unknown[][] = [];
  api.registerModelPath = async (...args) => {
    calls.push(args);
    if (!args[4]) throw refusal();
    return { status: "registered", registration_findings: [unverified] };
  };
  renderPath(); await fillPath();
  assert.ok(forceOption() === null, "force hidden before registering");
  submit(models.path.register);
  fireEvent.click(await screen.findByRole("checkbox", { name: models.register.forceDirectory }));
  submit(models.register.forceConfirm);
  await waitFor(() => assert.equal(calls.length, 2));
  assert.deepEqual(calls, [[9, "n1", "/models/qwen"], [9, "n1", "/models/qwen", undefined, true]]);
  await screen.findAllByText((text) => text.includes(`- ${unverifiedText}`));
});

test("manual storage registration shows the refusal and can retry the same directory with force", async () => {
  const calls: unknown[] = [];
  let registered = 0;
  api.importStorage = (async (_id: number, items: { force?: boolean }[]) => {
    calls.push(items);
    return items[0].force
      ? { imported: [{ rel_path: "custom", model_id: 4, registration_findings: [unverified] }], failed: [] }
      : { imported: [], failed: [{ rel_path: "custom", error: "rejected", error_detail: { code: "MODEL_DIRECTORY_REJECTED", params: refusal().params, message: "rejected" } }] };
  }) as never;
  render(<I18nextProvider i18n={i18n}><FeedbackHost /><RegisterStorageModelModal storageId={3} onClose={() => {}} onRegistered={() => { registered++; }} /></I18nextProvider>);
  fireEvent.change(screen.getByLabelText(models.register.relativePath), { target: { value: "custom" } });
  assert.ok(forceOption() === null, "force hidden before importing");
  fireEvent.click(screen.getByRole("button", { name: models.register.confirm }));
  await screen.findAllByText(new RegExp(`${unverifiedText} \\[${models.register.findingBlocking}\\]`));
  assert.equal(registered, 0);
  fireEvent.click(screen.getByRole("checkbox", { name: models.register.forceDirectory }));
  fireEvent.click(screen.getByRole("button", { name: new RegExp(`${models.register.forceConfirm}$`) }));
  await waitFor(() => assert.equal(registered, 1));
  assert.deepEqual(calls, [[{ rel_path: "custom" }], [{ rel_path: "custom", force: true }]]);
});

for (const entry of ["local preview", "register path", "storage import"]) {
  test(`${entry} hides force after a blocking finding or an agent upgrade error`, async (context) => {
    const toast = context.mock.method(message, "error", () => {});
    let error = refusal();
    let action: string;
    if (entry === "local preview") {
      await registerLocal(oneLocal);
      api.previewLocalModel = async () => { throw error; };
      await fillPath();
      action = models.register.parsePreview;
    } else if (entry === "register path") {
      api.storages = (async () => list(oneLocal)) as never;
      api.registerModelPath = async () => { throw error; };
      renderPath();
      await fillPath();
      action = models.path.register;
    } else {
      api.importStorage = async () => ({
        imported: [],
        failed: [{ rel_path: "custom", error: error.message, error_detail: { code: error.code, params: error.params, message: error.message } }],
      });
      render(<I18nextProvider i18n={i18n}><RegisterStorageModelModal storageId={3} onClose={() => {}} onRegistered={() => {}} /></I18nextProvider>);
      fireEvent.change(screen.getByLabelText(models.register.relativePath), { target: { value: "custom" } });
      action = models.register.confirm;
    }
    submit(action);
    await screen.findByRole("checkbox", { name: models.register.forceDirectory });
    error = refusal(false);
    submit(action);
    await screen.findByText((text) => text.includes(models.register.finding.empty_model_directory));
    assert.ok(forceOption() === null, "blocking finding withdraws the force option");
    error = new APIError("AGENT_UPGRADE_REQUIRED", {}, "upgrade the agent", 400);
    submit(action);
    const title = await screen.findByText(models.register.failedTitle);
    assert.equal(title.closest('[role="alert"]')?.getAttribute("data-status"), "danger");
    assert.ok(forceOption() === null, "upgrade error hides force");
    assert.equal(toast.mock.callCount(), 0, "failure shown only in the dialog");
  });
}
