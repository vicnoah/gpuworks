import assert from "node:assert/strict";
import { after, afterEach, test } from "node:test";
import React from "react";
import { I18nextProvider } from "react-i18next";
import { createI18n, dom } from "./helpers/dom.ts";
import type { EvaluateResponse, ProductWarning } from "../src/api.ts";
const { cleanup, render, screen, waitFor } = await import("@testing-library/react");
const userEvent = (await import("@testing-library/user-event")).default;
const { Form } = await import("antd");
const Summary = (await import("../src/pages/deploy/DeployStepSummary.tsx")).default;
afterEach(cleanup);
after(() => dom.window.close());

const templateImage = "quay.io/ascend/vllm-ascend:v0.32.0rc1";
const chosenImage = "quay.io/ascend/vllm-ascend:glm5.3-910b";

function evaluated(warnings: ProductWarning[]): EvaluateResponse {
  return { ok: true, warnings } as never;
}

// The summary with a form whose image is the chosen one; returns the form.
function renderSummary(i18n: Parameters<typeof I18nextProvider>[0]["i18n"], result: EvaluateResponse) {
  let form: ReturnType<typeof Form.useForm>[0] | undefined;
  function Harness() {
    const [instance] = Form.useForm();
    form = instance;
    return (
      <Form form={instance} initialValues={{ image: chosenImage }}>
        <Form.Item name="image" hidden><input /></Form.Item>
        <Summary result={result} error={null} loading={false} />
      </Form>
    );
  }
  render(<I18nextProvider i18n={i18n}><Harness /></I18nextProvider>);
  return () => form!;
}

for (const language of ["en", "zh"] as const) {
  test(`a template run on another image says where its arguments were validated and restores that image (${language})`, async () => {
    const { i18n } = await createI18n(["deploy"], language);
    const form = renderSummary(i18n, evaluated([{ code: "TEMPLATE_IMAGE_OVERRIDDEN", params: { image: templateImage, requested: chosenImage } }]));
    const alert = screen.getByRole("alert");
    assert.match(alert.textContent ?? "", language === "en"
      ? /The template's arguments were validated on quay\.io\/ascend\/vllm-ascend:v0\.32\.0rc1; another image may not accept them and fail to start\./
      : /模板参数是在 quay\.io\/ascend\/vllm-ascend:v0\.32\.0rc1 上验证的，换用其他镜像可能因参数不被支持而无法启动。/);
    assert.doesNotMatch(alert.textContent ?? "", /\{\{|TEMPLATE_IMAGE_OVERRIDDEN/);
    const restore = screen.getByRole("button", { name: language === "en" ? "Restore template image" : "恢复模板镜像" });
    await userEvent.setup().click(restore);
    await waitFor(() => assert.equal(form().getFieldValue("image"), templateImage));
  });
}

test("the restore action is reachable from the keyboard", async () => {
  const { i18n } = await createI18n(["deploy"]);
  const form = renderSummary(i18n, evaluated([{ code: "TEMPLATE_IMAGE_OVERRIDDEN", params: { image: templateImage, requested: chosenImage } }]));
  const user = userEvent.setup();
  const restore = screen.getByRole("button", { name: "Restore template image" });
  restore.focus();
  assert.equal(document.activeElement, restore);
  await user.keyboard("{Enter}");
  await waitFor(() => assert.equal(form().getFieldValue("image"), templateImage));
});

test("a patched template's warning offers the same restore, and an image warning without the template's image offers none", async () => {
  const { i18n } = await createI18n(["deploy"]);
  const form = renderSummary(i18n, evaluated([
    { code: "TEMPLATE_IMAGE_PINNED_BY_RUNTIME_PATCH", params: { image: templateImage, requested: chosenImage } },
    { code: "IMAGE_OVERRIDE_UNVERIFIED", params: { image: chosenImage } },
  ]));
  assert.equal(screen.getAllByRole("alert").length, 2);
  const restores = screen.getAllByRole("button", { name: "Restore template image" });
  assert.equal(restores.length, 1, "only the warning that names the template's image offers it");
  await userEvent.setup().click(restores[0]);
  await waitFor(() => assert.equal(form().getFieldValue("image"), templateImage));
});

test("no warning, no restore action", async () => {
  const { i18n } = await createI18n(["deploy"]);
  renderSummary(i18n, evaluated([]));
  assert.equal(screen.queryByRole("button", { name: "Restore template image" }), null);
  assert.equal(screen.queryByRole("alert"), null);
});
