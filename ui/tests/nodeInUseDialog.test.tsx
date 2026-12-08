import assert from "node:assert/strict";
import fs from "node:fs";
import { afterEach, test } from "node:test";
import { JSDOM } from "jsdom";
import React from "react";
import { createInstance } from "i18next";
import { I18nextProvider, initReactI18next } from "react-i18next";

const dom = new JSDOM("<!doctype html><html><body></body></html>", { url: "http://localhost/nodes" });
for (const name of ["window", "document", "navigator", "HTMLElement", "HTMLTextAreaElement", "SVGElement", "Element", "Node", "MutationObserver", "ShadowRoot"] as const) {
  Object.defineProperty(globalThis, name, { value: dom.window[name], configurable: true });
}
Object.defineProperty(globalThis, "getComputedStyle", { value: (element: Element) => dom.window.getComputedStyle(element), configurable: true });
class ResizeObserverStub { observe() {} unobserve() {} disconnect() {} }
Object.defineProperty(globalThis, "ResizeObserver", { value: ResizeObserverStub, configurable: true });

const nodes = JSON.parse(fs.readFileSync(new URL("../src/i18n/locales/en/nodes.json", import.meta.url), "utf8"));
const common = JSON.parse(fs.readFileSync(new URL("../src/i18n/locales/en/common.json", import.meta.url), "utf8"));
const i18n = createInstance();
await i18n.use(initReactI18next).init({ lng: "en", resources: { en: { nodes, common } }, defaultNS: "nodes", interpolation: { escapeValue: false } });

const { cleanup, fireEvent, render, screen, waitFor } = await import("@testing-library/react");
const { MemoryRouter } = await import("react-router-dom");
const { default: NodeInUseDialog } = await import("../src/pages/nodes/NodeInUseDialog.tsx");
const { deploymentReferences } = await import("../src/deploymentReferences.ts");

afterEach(() => cleanup());

function show(props: Partial<React.ComponentProps<typeof NodeInUseDialog>>) {
  const calls = { closed: 0, deleted: 0 };
  render(<MemoryRouter><I18nextProvider i18n={i18n}><NodeInUseDialog name="gpu-01" deployments={[]} deletable={false}
    onClose={() => { calls.closed++; }} onDeleteWith={async () => { calls.deleted++; }} {...props} /></I18nextProvider></MemoryRouter>);
  return calls;
}

// The params of a NODE_IN_USE refusal are read as the server sent them; anything else is dropped.
test("the refusal's params give the deployments and whether the server lets them go", () => {
  assert.deepEqual(deploymentReferences({ deletable_with_deployments: true, deployments: [{ id: 7, name: "a", state: "stopped", instances: 0 }, { name: "no id" }, null] }),
    { deployments: [{ id: 7, name: "a", state: "stopped", instances: 0 }], deletable: true });
  assert.deepEqual(deploymentReferences(undefined), { deployments: [], deletable: false });
  assert.deepEqual(deploymentReferences({ deletable_with_deployments: "true", deployments: "x" }), { deployments: [], deletable: false });
});

test("a node only running deployments use lists them and closes without deleting", () => {
  const calls = show({ deployments: [{ id: 9, name: "live", state: "active", instances: 1 }, { id: 4, name: "", state: "deleting", instances: 2 }] });
  assert.ok(screen.getByRole("dialog", { name: "“gpu-01” is used by deployments" }));
  assert.ok(screen.getByText(nodes.inUse.running));
  assert.equal(screen.getByRole("link", { name: "live" }).getAttribute("href"), "/deployments?deployment=9");
  assert.equal(screen.getByRole("link", { name: "#4" }).getAttribute("href"), "/deployments?deployment=4", "an unnamed deployment is linked by its id");
  assert.ok(screen.getByText("deleting · instances: 2"));
  assert.equal(screen.queryByRole("button", { name: /Delete the node/ }), null);
  fireEvent.click(screen.getAllByRole("button", { name: common.actions.close }).at(-1)!);
  assert.deepEqual(calls, { closed: 1, deleted: 0 });
});

test("stopped deployments can go with the node, once, while the deletion runs", async () => {
  let finish!: () => void;
  let deleted = 0;
  show({ deletable: true, deployments: [{ id: 7, name: "pinned", state: "stopped", instances: 0 }],
    onDeleteWith: () => { deleted++; return new Promise<void>((resolve) => { finish = resolve; }); } });
  assert.ok(screen.getByText("These 1 deployments are stopped with no instances left."));
  const remove = screen.getByRole("button", { name: "Delete the node and these 1 deployments" });
  fireEvent.click(remove);
  await waitFor(() => assert.equal((screen.getAllByRole("button", { name: common.actions.close }).at(-1) as HTMLButtonElement).disabled, true));
  fireEvent.click(remove);
  assert.equal(deleted, 1, "a second click while deleting sends nothing");
  finish();
  await waitFor(() => assert.equal((screen.getAllByRole("button", { name: common.actions.close }).at(-1) as HTMLButtonElement).disabled, false));
});

// A refusal that came after the agent was uninstalled says so, whatever the
// deployments are (GWKS-588).
test("a refusal after the agent was uninstalled says the node stays offline", () => {
  show({ agentUninstalled: true, deployments: [{ id: 9, name: "live", state: "active", instances: 1 }] });
  assert.ok(screen.getByText(nodes.inUse.agentUninstalled));
  cleanup();
  show({ deployments: [{ id: 9, name: "live", state: "active", instances: 1 }] });
  assert.equal(screen.queryByText(nodes.inUse.agentUninstalled), null);
});
