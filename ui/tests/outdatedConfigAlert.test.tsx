import assert from "node:assert/strict";
import { after, afterEach, test } from "node:test";
import React from "react";
import { I18nextProvider } from "react-i18next";
import { createI18n, dom } from "./helpers/dom.ts";

// The deployment detail says when instances still run a configuration from
// before the last launch change (a save without a restart left them behind),
// with the count and time the server gives, and offers the restart that
// applies it. Nothing is shown when nothing lags.

const { i18n, locale } = await createI18n(["deployments"], "en");
const { cleanup, render, screen } = await import("@testing-library/react");
const { default: userEvent } = await import("@testing-library/user-event");
const { MemoryRouter } = await import("react-router-dom");
const { OutdatedConfigAlert } = await import("../src/pages/DeploymentLifecycleActions.tsx");
const { formatTime } = await import("../src/i18n/datetime.ts");
type Deployment = import("../src/api.ts").Deployment;

afterEach(cleanup);
after(() => dom.window.close());
const restart = locale.deployments.detail.restart;

function mount(dep: Deployment) {
  render(
    <MemoryRouter>
      <I18nextProvider i18n={i18n}>
        <OutdatedConfigAlert dep={dep} onChanged={() => {}} />
      </I18nextProvider>
    </MemoryRouter>,
  );
  return userEvent.setup({ document: dom.window.document });
}
const dep = (over: Partial<Deployment>) => ({ id: 7, name: "qwen", desired_state: "active", replicas: 2, ...over }) as Deployment;

test("lagging instances are named with the time of the change, and Restart asks how to restart", async () => {
  const changed = "2026-12-07T04:00:00Z";
  const user = mount(dep({ outdated_instances: 1, launch_config_changed_at: changed }));
  const notice = screen.getByRole("alert");
  assert.equal(notice.textContent?.includes(restart.outdated_one.replace("{{count}}", "1").replace("{{time}}", formatTime(changed))), true, notice.textContent ?? "");
  await user.click(screen.getByRole("button", { name: restart.action }));
  assert.ok(await screen.findByText(restart.confirmTitle));
});

test("nothing is shown when no instance lags", () => {
  mount(dep({}));
  assert.equal(screen.queryByRole("alert"), null);
});
