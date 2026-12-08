import assert from "node:assert/strict";
import { after, afterEach, test } from "node:test";
import React from "react";
import { I18nextProvider } from "react-i18next";
import { createI18n, dom } from "./helpers/dom.ts";

// The give-up notice and the rebuild and give-up timeline entries word the
// failed attempt from its code (the server's last_runtime_failure and the
// entries' failure param) in the reader's language, as the instance panel
// does; the English message is only the fallback for a row without a code.

const { i18n } = await createI18n(["deployments", "ai"], "zh");
const { cleanup, render, screen } = await import("@testing-library/react");
const { MemoryRouter } = await import("react-router-dom");
const { ReplicaRetryAlert } = await import("../src/pages/DeploymentLifecycleActions.tsx");
const { instanceEventText } = await import("../src/pages/instanceEvents.ts");
type Deployment = import("../src/api.ts").Deployment;

afterEach(cleanup);
after(() => dom.window.close());

const english = "container exited (code 1): AssertionError";
const failure = {
  code: "CONTAINER_EXITED",
  params: { exit_code: 1, phase: "health_check", causes: [{ code: "KV_OFFLOAD_UNSUPPORTED", message: "kv offload unsupported" }] },
  message: english,
};
const worded = "容器已退出，退出码 1。输出显示：镜像的引擎不支持 KV 卸载。";

function mount(dep: Deployment) {
  render(
    <MemoryRouter>
      <I18nextProvider i18n={i18n}>
        <ReplicaRetryAlert dep={dep} onChanged={() => {}} />
      </I18nextProvider>
    </MemoryRouter>,
  );
}
const dep = (over: Partial<Deployment>) => ({ id: 7, name: "qwen", desired_state: "active", replicas: 1, ...over }) as Deployment;

test("the give-up notice words the newest failure from its code", () => {
  mount(dep({ retry_exhausted: { index: 0, failed_attempts: 3, last_failure: english, last_runtime_failure: failure } }));
  assert.ok(screen.getByText(`有一个副本连续失败 3 次，已停止重建：${worded}`));
  assert.equal(screen.queryByText(new RegExp("AssertionError")), null, "the English message is not shown next to the coded reason");
});

test("a give-up notice of a row without a code shows its message", () => {
  mount(dep({ retry_exhausted: { index: 0, failed_attempts: 3, last_failure: english } }));
  assert.ok(screen.getByText(`有一个副本连续失败 3 次，已停止重建：${english}`));
});

test("the rebuild and give-up entries word the failed attempt from its code", () => {
  const t = i18n.getFixedT("zh", "deployments") as never;
  const tc = i18n.getFixedT("zh", "common") as never;
  const at = "2026-12-02T00:00:00Z";
  assert.equal(
    instanceEventText(t, tc, { kind: "schedule", code: "UNIT_RETRY_EXHAUSTED", params: { attempts: 3, reason: english, failure }, created_at: at }),
    `已放弃重试：连续失败 3 次（${worded}）`,
  );
  assert.equal(
    instanceEventText(t, tc, { kind: "lifecycle", code: "REPLICA_REBUILT", params: { replica: 1, attempt: 2, node: "gpu-3", reason: english, failure }, created_at: at }),
    `副本 1 失败后已自动重建（第 2 次尝试，放在 gpu-3）；上次失败：${worded}`,
  );
  // An entry written before entries carried the code keeps its message.
  assert.equal(
    instanceEventText(t, tc, { kind: "schedule", code: "UNIT_RETRY_EXHAUSTED", params: { attempts: 3, reason: english }, created_at: at }),
    `已放弃重试：连续失败 3 次（${english}）`,
  );
});
