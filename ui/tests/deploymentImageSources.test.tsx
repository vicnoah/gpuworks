// The shared fixture installs an isolated DOM and the original cleanup hooks in each test process.
import { assert, test, React, I18nextProvider, render, waitFor, within, screen, userEvent, listPage, i18n, locale, APIError, stub, deployment, openDetail, drawer } from "./helpers/deploymentLifecycle.tsx";

const { FeedbackHost } = await import("../src/ui-kit/feedback/index.tsx");

// A deployment whose template now lists other image sources than the ones
// its snapshot pulls from is marked on its list row and in its drawer, with
// the refresh that takes the template's sources (ADR 0038, 2026-12-09
// amendment). Whether they are out of date is the server's
// (image_sources_outdated); the console compares nothing.
const sources = locale.detail.imageSources;
const tCommon = i18n.getFixedT("en", "common");

// The page's toasts land in the app's feedback host, which the page itself
// does not mount.
async function openWithNotices() {
  render(<I18nextProvider i18n={i18n}><FeedbackHost /></I18nextProvider>);
  await openDetail();
}

// The drawer's notice of out-of-date image sources (the drawer can hold other
// notices beside it).
function sourcesNotice(): HTMLElement {
  const notice = within(drawer()).getByText(sources.outdated).closest<HTMLElement>("[role=alert]");
  assert.ok(notice, "the out-of-date sources notice is an alert");
  return notice;
}

test("an outdated deployment is marked on its row and in its drawer, and Refresh posts once and reads it again", async () => {
  let outdated = true;
  stub("deploymentsPage", async () => listPage([deployment({ image_sources_outdated: outdated }), deployment({ id: 2, name: "current-deployment" })]));
  let loads = 0;
  stub("deployment", async () => { loads += 1; return deployment(outdated ? { image_sources_outdated: true } : {}); });
  const calls: number[] = [];
  stub("refreshDeploymentImageSources", async (id: number) => { calls.push(id); outdated = false; return deployment(); });
  await openWithNotices();

  const rows = screen.getAllByText(locale.page.imageSourcesOutdated);
  assert.equal(rows.length, 1, "only the outdated row is marked");
  assert.ok(rows[0].closest("tr")?.textContent?.includes("lifecycle-deployment"));
  const notice = sourcesNotice();
  assert.ok(within(notice).getByText(sources.outdatedFix));

  const before = loads;
  await userEvent.setup().click(within(notice).getByRole("button", { name: sources.refresh }));
  await waitFor(() => assert.deepEqual(calls, [1]));
  assert.ok(await screen.findByText(sources.refreshed));
  await waitFor(() => assert.ok(loads > before, "the drawer reads the deployment again"));
  await waitFor(() => assert.ok(within(drawer()).queryByText(sources.outdated) === null, "the notice goes once the server stops marking it"));
});

test("Refresh answers to the keyboard", async () => {
  stub("deploymentsPage", async () => listPage([deployment({ image_sources_outdated: true })]));
  stub("deployment", async () => deployment({ image_sources_outdated: true }));
  const calls: number[] = [];
  stub("refreshDeploymentImageSources", async (id: number) => { calls.push(id); return deployment(); });
  await openDetail();
  const button = within(sourcesNotice()).getByRole("button", { name: sources.refresh });
  button.focus();
  await userEvent.setup().keyboard("{Enter}");
  await waitFor(() => assert.deepEqual(calls, [1]));
});

test("a refused refresh says why in the reader's words and keeps the notice", async () => {
  stub("deploymentsPage", async () => listPage([deployment({ image_sources_outdated: true })]));
  stub("deployment", async () => deployment({ image_sources_outdated: true }));
  stub("refreshDeploymentImageSources", async () => {
    throw new APIError("DEPLOYMENT_IMAGE_SOURCES_CURRENT", { deployment: "lifecycle-deployment" }, "the deployment's image sources are not out of date: nothing to refresh", 409);
  });
  await openWithNotices();
  await userEvent.setup().click(within(sourcesNotice()).getByRole("button", { name: sources.refresh }));
  const reason = tCommon("apiError.DEPLOYMENT_IMAGE_SOURCES_CURRENT");
  assert.ok(await screen.findByText(sources.refreshFailed.replace("{{detail}}", reason)));
  assert.ok(sourcesNotice());
});

test("nothing is marked or offered while the server sends no mark", async () => {
  stub("deploymentsPage", async () => listPage([deployment()]));
  stub("deployment", async () => deployment());
  await openDetail();
  assert.ok(screen.queryByText(locale.page.imageSourcesOutdated) === null);
  assert.ok(within(drawer()).queryByRole("button", { name: sources.refresh }) === null);
});
