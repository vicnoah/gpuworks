import { useCallback, useLayoutEffect, useRef, useState, type RefObject } from "react";

/** How close to the bottom still counts as reading the latest message. */
export const FOLLOW_SLACK_PX = 80;

function nearBottom(el: HTMLElement): boolean {
  return el.scrollHeight - el.scrollTop - el.clientHeight <= FOLLOW_SLACK_PX;
}

/**
 * useFollowLatest keeps a scrolling message list on its newest content while
 * the reader is at the bottom, and stops following once they scroll up to
 * read something earlier - the list never pulls the page from under them.
 * `content` changes whenever anything in the list may have grown (a streamed
 * delta, a step, a card); `turnCount` growing means the reader just sent
 * something, which always brings them back to the bottom. `behind` is true
 * when following has stopped and newer content sits below the view: the
 * panel offers a way back (`jumpToLatest`). `onScroll` goes on the list
 * itself: the list may mount after the hook (the panel's drawer renders its
 * body when first opened), so no listener is attached from an effect.
 */
export function useFollowLatest(container: RefObject<HTMLElement | null>, content: unknown, turnCount: number) {
  const following = useRef(true);
  const [behind, setBehind] = useState(false);
  const turns = useRef(turnCount);

  const scrollToBottom = useCallback(() => {
    const el = container.current;
    if (el) el.scrollTop = el.scrollHeight;
  }, [container]);

  const jumpToLatest = useCallback(() => {
    following.current = true;
    setBehind(false);
    scrollToBottom();
  }, [scrollToBottom]);

  // The reader's own scrolling decides whether the list follows.
  const onScroll = useCallback(() => {
    const el = container.current;
    if (!el) return;
    following.current = nearBottom(el);
    if (following.current) setBehind(false);
  }, [container]);

  // Before paint, so the newest content never flashes below the fold.
  useLayoutEffect(() => {
    const el = container.current;
    if (!el) return;
    if (turnCount > turns.current) following.current = true;
    turns.current = turnCount;
    if (following.current) {
      scrollToBottom();
      setBehind(false);
    } else if (!nearBottom(el)) {
      setBehind(true);
    }
  }, [container, content, turnCount, scrollToBottom]);

  return { behind, jumpToLatest, onScroll };
}
