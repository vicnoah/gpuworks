// The assistant's message list follows the newest content while the reader is
// at the bottom, stops when they scroll up to read, offers a way back once
// newer content arrives below, and returns to the bottom when they send.
import assert from "node:assert/strict";
import { afterEach, test } from "node:test";
import React, { useRef } from "react";
import "./helpers/dom.ts";

const { act, cleanup, fireEvent, render, screen } = await import("@testing-library/react");
const userEvent = (await import("@testing-library/user-event")).default;
const { useFollowLatest, FOLLOW_SLACK_PX } = await import("../src/assistant/useFollowLatest.ts");

afterEach(cleanup);

// jsdom lays nothing out: the list's geometry is set by hand. The view is 400px
// tall; the content is `height` tall.
function layout(el: HTMLElement, height: number) {
  Object.defineProperty(el, "clientHeight", { configurable: true, value: 400 });
  Object.defineProperty(el, "scrollHeight", { configurable: true, value: height });
}

// The list mounts after the hook, as the panel's drawer body does when first
// opened: following must not depend on the list existing at the first render.
function Harness({ content, turns, shown = true }: { content: number; turns: number; shown?: boolean }) {
  const list = useRef<HTMLDivElement>(null);
  const { behind, jumpToLatest, onScroll } = useFollowLatest(list, content, turns);
  return (
    <div>
      {shown && <div ref={list} onScroll={onScroll} data-testid="list">{`content ${content}`}</div>}
      {behind && <button type="button" onClick={jumpToLatest}>Latest message</button>}
    </div>
  );
}

function mount() {
  const view = render(<Harness content={0} turns={1} shown={false} />);
  view.rerender(<Harness content={0} turns={1} />);
  const list = screen.getByTestId("list");
  return {
    list,
    grow(height: number, content: number, turns = 1) {
      layout(list, height);
      view.rerender(<Harness content={content} turns={turns} />);
    },
    scrollTo(top: number) {
      list.scrollTop = top;
      fireEvent.scroll(list);
    },
  };
}

test("new content keeps the reader at the bottom while they are there", () => {
  const { list, grow } = mount();
  grow(1000, 1);
  assert.equal(list.scrollTop, 1000);
  grow(1600, 2);
  assert.equal(list.scrollTop, 1600);
  assert.equal(screen.queryByRole("button", { name: "Latest message" }), null);
});

test("scrolling up stops following; newer content below offers the way back", async () => {
  const { list, grow, scrollTo } = mount();
  grow(1000, 1);
  scrollTo(200); // reading something earlier
  grow(1600, 2);
  assert.equal(list.scrollTop, 200, "the list must not pull the reader down");
  const latest = screen.getByRole("button", { name: "Latest message" });
  await userEvent.click(latest);
  assert.equal(list.scrollTop, 1600);
  assert.equal(screen.queryByRole("button", { name: "Latest message" }), null);
  grow(2000, 3);
  assert.equal(list.scrollTop, 2000, "following resumes after the jump");
});

test("scrolling back near the bottom resumes following and hides the button", () => {
  const { list, grow, scrollTo } = mount();
  grow(1000, 1);
  scrollTo(100);
  grow(1400, 2);
  assert.ok(screen.getByRole("button", { name: "Latest message" }));
  act(() => scrollTo(1400 - 400 - FOLLOW_SLACK_PX + 10));
  assert.equal(screen.queryByRole("button", { name: "Latest message" }), null);
  grow(1800, 3);
  assert.equal(list.scrollTop, 1800);
});

test("sending a new turn brings the reader back to the bottom", () => {
  const { list, grow, scrollTo } = mount();
  grow(1000, 1);
  scrollTo(0);
  grow(1500, 2, 2);
  assert.equal(list.scrollTop, 1500);
  assert.equal(screen.queryByRole("button", { name: "Latest message" }), null);
});

test("the button is reachable by keyboard", async () => {
  const { list, grow, scrollTo } = mount();
  grow(1000, 1);
  scrollTo(0);
  grow(1500, 2);
  const latest = screen.getByRole("button", { name: "Latest message" });
  latest.focus();
  await userEvent.keyboard("{Enter}");
  assert.equal(list.scrollTop, 1500);
});
