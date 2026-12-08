import { useCallback, useEffect, useState, useSyncExternalStore } from "react";

const COLLAPSED_KEY = "gpuworks.playground.sidebar-collapsed";
// Matches playground.css: at this width the open list lies over the chat.
export const NARROW_QUERY = "(max-width: 768px)";

function subscribe(listener: () => void) {
  if (typeof window === "undefined" || typeof window.matchMedia !== "function") return () => {};
  const media = window.matchMedia(NARROW_QUERY);
  media.addEventListener("change", listener);
  return () => media.removeEventListener("change", listener);
}

function narrowNow() {
  return typeof window !== "undefined" && typeof window.matchMedia === "function" && window.matchMedia(NARROW_QUERY).matches;
}

function readPreference(): boolean {
  try {
    return localStorage.getItem(COLLAPSED_KEY) === "1";
  } catch {
    // Blocked storage only loses the preference.
    return false;
  }
}

/**
 * The conversation list's collapsed state. On a wide screen it is the user's
 * preference and is kept per browser. On a narrow one the open list covers
 * the chat, so it starts collapsed and opening it is temporary: nothing is
 * saved, and widening the window shows the preference again.
 */
export function useConversationListCollapse(): [boolean, (collapsed: boolean) => void] {
  const narrow = useSyncExternalStore(subscribe, narrowNow, () => false);
  const [preferred, setPreferred] = useState(readPreference);
  const [narrowOpen, setNarrowOpen] = useState(false);
  useEffect(() => {
    if (!narrow) setNarrowOpen(false);
  }, [narrow]);
  const setCollapsed = useCallback((next: boolean) => {
    if (narrow) {
      setNarrowOpen(!next);
      return;
    }
    setPreferred(next);
    try { localStorage.setItem(COLLAPSED_KEY, next ? "1" : "0"); } catch { /* only the preference is lost */ }
  }, [narrow]);
  return [narrow ? !narrowOpen : preferred, setCollapsed];
}
