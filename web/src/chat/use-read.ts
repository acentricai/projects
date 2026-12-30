import { useEffect, useEffectEvent, type RefObject } from "react";

/**
 * Reports the newest message as read once the person can see it: the window has
 * the focus, nothing covers the conversation, and it is scrolled to its end.
 * Loading a message is not reading it.
 */
export function useRead(column: RefObject<HTMLElement | null>, unread: number, read: (number: number) => Promise<void>) {
  const report = useEffectEvent(read);
  useEffect(() => {
    const el = column.current?.parentElement;
    if (!el || !unread) return;
    let closed = false;
    let pending = false;
    let retry: number | undefined;
    function check() {
      if (
        closed ||
        pending ||
        document.hidden ||
        !document.hasFocus() ||
        !el?.clientHeight ||
        el.closest('[inert], [aria-hidden="true"]') ||
        el.scrollHeight - el.scrollTop - el.clientHeight > 1
      )
        return;
      pending = true;
      report(unread).then(stop, () => {
        pending = false;
        if (!closed) retry = window.setTimeout(check, 5000);
      });
    }
    const observer = new MutationObserver(check);
    // ScrollFade says here whether something is hidden below.
    observer.observe(el, { attributes: true, attributeFilter: ["data-bottom"] });
    // The drawer, the account settings and the pane can cover the conversation.
    for (let parent = el.parentElement; parent; parent = parent.parentElement)
      observer.observe(parent, { attributes: true, attributeFilter: ["inert", "aria-hidden"] });
    document.addEventListener("visibilitychange", check);
    window.addEventListener("focus", check);
    window.addEventListener("online", check);
    check();
    function stop() {
      closed = true;
      window.clearTimeout(retry);
      observer.disconnect();
      document.removeEventListener("visibilitychange", check);
      window.removeEventListener("focus", check);
      window.removeEventListener("online", check);
    }
    return stop;
  }, [column, unread]);
}
