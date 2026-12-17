import { dom } from "./helpers/dom.ts";
import assert from "node:assert/strict";
import { afterEach, test } from "node:test";
import React from "react";

const { cleanup, render, screen } = await import("@testing-library/react");
const userEvent = (await import("@testing-library/user-event")).default;
const { default: ClippedText } = await import("../src/ui-kit/ClippedText.tsx");

afterEach(cleanup);

test("vertically clamped labels expose the full label and tolerate one pixel of rounding", async (t) => {
  t.mock.getter(dom.window.Element.prototype, "clientHeight", () => 32);
  t.mock.getter(dom.window.Element.prototype, "scrollHeight", function (this: Element) {
    return this.textContent === "Wrapped label" ? 48 : 33;
  });
  render(<>
    <ClippedText value="Fits" axis="vertical" />
    <ClippedText value="Wrapped label" axis="vertical" />
  </>);
  assert.equal(screen.getByText("Fits").tabIndex, -1);
  const label = screen.getByText("Wrapped label");
  await userEvent.setup().tab();
  assert.ok(document.activeElement === label, "Tab reaches the vertically clipped label");
  assert.equal((await screen.findByRole("tooltip")).textContent, "Wrapped label");
});
