import assert from "node:assert/strict";
import { afterEach, test } from "node:test";
import React from "react";
import { I18nextProvider } from "react-i18next";
import { createI18n, dom } from "./helpers/dom.ts";
import { account, cloudEntry, kubeEntry, servePlatforms } from "./helpers/platformFixtures.ts";

const en = await createI18n(["providers", "kubernetes"], "en");
const zh = await createI18n(["providers", "kubernetes"], "zh");
const languages = { en: en.i18n, zh: zh.i18n };

const { MemoryRouter } = await import("react-router-dom");
const { cleanup, render, screen, within } = await import("@testing-library/react");
const { default: userEvent } = await import("@testing-library/user-event");
const { default: CloudProvidersPage } = await import("../src/pages/CloudProvidersPage.tsx");
const { api } = await import("../src/api.ts");
const { FeedbackHost } = await import("../src/ui-kit/feedback/index.tsx");
import type { ProviderCluster } from "../src/api";

const original = { ...api };
(globalThis as unknown as { CSS?: unknown }).CSS ??= { escape: (value: string) => value.replace(/[^\w-]/g, (char) => `\\${char}`) };
afterEach(() => { cleanup(); Object.assign(api, original); });

function renderPage(address = "/providers", language: keyof typeof languages = "en") {
  const view = render(
    <I18nextProvider i18n={languages[language]}>
      <FeedbackHost />
      <MemoryRouter initialEntries={[address]}>
        <CloudProvidersPage />
      </MemoryRouter>
    </I18nextProvider>,
  );
  return { view, user: userEvent.setup({ document: dom.window.document }) };
}

const rowOf = async (name: string) => (await screen.findByText(name, { selector: "td" })).closest("tr") as HTMLElement;
const statusCell = async (name: string) =>
  within(await rowOf(name)).getAllByRole("cell")[
    screen.getAllByRole("columnheader").findIndex((header) => ["Status", "状态"].includes(header.textContent ?? ""))
  ];

for (const language of ["en", "zh"] as const) {
  test(`in ${language} collapsed cloud account row surfaces server-computed alerts beside provider.state`, async () => {
    const ali = account(3, "ali-prod", "aliyun", {
      state: "valid",
      node_count: 2,
      alerts: [
        { code: "node_conflict", severity: "warning", count: 1 },
        { code: "cluster_stalled", severity: "warning", count: 1 },
        { code: "permission_missing", severity: "warning" },
      ],
    });
    servePlatforms(api, { providers: [ali], clusters: [] });
    renderPage("/providers", language);

    const cell = await statusCell("ali-prod");
    if (language === "zh") {
      assert.ok(within(cell).getByText("有效"));
      assert.ok(within(cell).getByText("1 台节点冲突"));
      assert.ok(within(cell).getByText("1 个集群未接入"));
      assert.ok(within(cell).getByText("部分权限不足"));
    } else {
      assert.ok(within(cell).getByText("Valid"));
      assert.ok(within(cell).getByText("1 node conflict"));
      assert.ok(within(cell).getByText("1 cluster stalled"));
      assert.ok(within(cell).getByText("Partial permissions"));
    }
  });
}

test("standalone active and stalled clusters surface node conflicts and uninstall guidance", async () => {
  const partial = kubeEntry({
    id: 10,
    uuid: "k-partial",
    name: "k8s-partial",
    state: "active",
    node_count: 2,
    conflicts: [
      { node_name: "gpu-dup-1", reason: "host_agent_conf", remediation_command: "gpuworks-agent uninstall", reported_at: "2026-12-08T06:00:00Z" },
    ],
  });
  const blocked = kubeEntry({
    id: 11,
    uuid: "k-blocked",
    name: "k8s-blocked",
    cluster_uid: "",
    node_count: 0,
    stalled: true,
    state: "stalled",
    stalled_reason: "node_conflict",
    conflicts: [
      { node_name: "gpu-all-1", reason: "state_dir_locked", remediation_command: "gpuworks-agent uninstall", reported_at: "2026-12-08T06:01:00Z" },
    ],
  });

  servePlatforms(api, { providers: [], clusters: [partial, blocked] });
  const { user } = renderPage("/providers?open=kk-partial", "zh");

  const partialStatus = await statusCell("k8s-partial");
  assert.ok(within(partialStatus).getByText("正常"));
  assert.ok(within(partialStatus).getByText("1 台节点冲突"));
  assert.ok(await screen.findByText("gpu-dup-1"));
  assert.ok(screen.getByText("状态目录已存在宿主机 agent 配置"));
  assert.ok(screen.getByText("gpuworks-agent uninstall"));

  const blockedStatus = await statusCell("k8s-blocked");
  assert.ok(within(blockedStatus).getByText("长时间未接入"));
  assert.ok(within(blockedStatus).getByText("1 台节点冲突"));
  await user.click(within(blockedStatus).getByRole("button", { name: "排查" }));
  assert.ok(await screen.findByText("节点冲突导致未接入"));
  assert.ok(screen.getByText("gpu-all-1"));
});

test("cloud managed ACK cluster group shows node conflict badge and details when expanded", async () => {
  const ali = account(3, "ali-ack", "aliyun", {
    state: "valid",
    node_count: 2,
    alerts: [{ code: "node_conflict", severity: "warning", count: 1 }],
  });
  const ackEntry = cloudEntry({
    uuid: "c-ack-1",
    name: "ack-gpu",
    node_count: 2,
    state: "active",
    conflicts: [
      { node_name: "cn-shanghai.192.0.2.9", reason: "host_agent_conf", remediation_command: "gpuworks-agent uninstall", reported_at: "2026-12-08T06:02:00Z" },
    ],
  });
  const ackCluster: ProviderCluster = {
    external_id: "c-gpu",
    name: "ack-gpu",
    region: "cn-shanghai",
    version: "1.35.7-aliyun.1",
    type: "ack_managed",
    type_label: { en: "ACK managed", zh: "ACK 托管版" },
    state: "running",
    running: true,
    public_api: true,
    connectable: false,
    agent_image_source: "swr",
    entry: { uuid: ackEntry.uuid, name: ackEntry.name },
    gpu_pools: [{ id: "np-l20", name: "l20", gpu_model: "NVIDIA L20", gpu_count: 1, nodes: 3, vendor: "nvidia", in_entry: true }],
  };

  servePlatforms(api, { providers: [ali], clusters: [ackEntry], providerClusters: { 3: [ackCluster] } });
  renderPage("/providers?open=p3&cluster=c-ack-1", "zh");

  assert.ok(await screen.findByText("cn-shanghai.192.0.2.9"));
  assert.ok(screen.getByText("1 台节点因冲突未接入"));
  assert.ok(screen.getByText("gpuworks-agent uninstall"));
});

test("mixed conflict reasons show remediation command only on the node that needs it", async () => {
  const mixed = kubeEntry({
    id: 12,
    uuid: "k-mixed-1",
    name: "mixed-conflicts",
    node_count: 1,
    state: "active",
    conflicts: [
      { node_name: "gpu-host-dup", reason: "host_agent_conf", remediation_command: "gpuworks-agent uninstall", reported_at: "2026-12-08T06:00:00Z" },
      { node_name: "gpu-other-entry", reason: "node_taken", conflicting_entry: "other-pool", reported_at: "2026-12-08T06:01:00Z" },
    ],
  });
  servePlatforms(api, { providers: [], clusters: [mixed] });
  renderPage("/providers?open=kk-mixed-1", "en");

  const hostNodeEl = await screen.findByText("gpu-host-dup");
  const otherNodeEl = screen.getByText("gpu-other-entry");
  const hostItem = hostNodeEl.closest("li");
  const otherItem = otherNodeEl.closest("li");
  assert.ok(hostItem?.textContent?.includes("gpuworks-agent uninstall"));
  assert.ok(!otherItem?.textContent?.includes("gpuworks-agent uninstall"));
  assert.equal(screen.getAllByText("gpuworks-agent uninstall").length, 1);
});
