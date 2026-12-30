import { useLayoutEffect, useRef, type RefObject, type UIEvent } from "react";

const glideMs = 380;

/**
 * Keeps a scroller at its end as `key` changes, unless you scroll away.
 * `content` is the scroller's only child.
 */
export function useFollow(
  content: RefObject<HTMLElement | null>,
  key: unknown,
  on = true,
) {
  const following = useRef(true);
  const frame = useRef(0);
  const placed = useRef(false);
  /** Where the scroller was last, by our own doing or as an event told. */
  const seen = useRef(0);

  const stop = () => {
    cancelAnimationFrame(frame.current);
    frame.current = 0;
  };
  function glide() {
    const el = content.current?.parentElement;
    if (!el || frame.current) return;
    const end = () => el.scrollHeight - el.clientHeight;
    // The wheel and touch stop a glide by themselves. Keys and the scrollbar only
    // move the scroller, and its event comes later. Nobody may be pulled back.
    const left = () => el.scrollTop < Math.min(seen.current, end()) - 1;
    if (left()) {
      following.current = false;
      return;
    }
    let from = el.scrollTop;
    let target = end();
    // Sizes are rounded, so a pixel short still counts as the end.
    if (target - from < 2) return;
    // Zero when motion is reduced.
    const speed = Number(getComputedStyle(el).getPropertyValue("--speed"));
    let start = performance.now();
    const step = (time: number) => {
      if (left()) {
        frame.current = 0;
        seen.current = el.scrollTop;
        following.current = end() - seen.current < 24;
        return;
      }
      // More arrived on the way: ease to the new end from here.
      if (end() > target + 1) {
        from = el.scrollTop;
        start = time;
      }
      target = end();
      const t = speed ? (time - start) / (glideMs * speed) : 1;
      const eased = t >= 1 ? 1 : 1 - 2 ** (-10 * Math.max(0, t));
      el.scrollTop = from + (target - from) * eased;
      seen.current = el.scrollTop;
      frame.current = t >= 1 ? 0 : requestAnimationFrame(step);
    };
    frame.current = requestAnimationFrame(step);
  }

  useLayoutEffect(() => {
    const el = content.current?.parentElement;
    if (!on || !el) return;
    // Start at the end, then glide.
    if (!placed.current) {
      el.scrollTop = el.scrollHeight;
      seen.current = el.scrollTop;
    } else if (following.current) glide();
    placed.current = true;
  }, [key, on]);
  useLayoutEffect(() => {
    if (!on || !content.current) return;
    // Markdown may finish rendering after the message was inserted.
    const observer = new ResizeObserver(() => {
      if (following.current) glide();
    });
    observer.observe(content.current);
    return () => {
      observer.disconnect();
      stop();
    };
  }, [content, on]);

  return {
    follow: () => {
      following.current = true;
      seen.current = content.current?.parentElement?.scrollTop ?? 0;
      if (on) glide();
    },
    handlers: {
      onWheel: stop,
      onKeyDown: stop, // A smooth scroll starts too slowly to be noticed below.
      onTouchMove: stop,
      onScroll: ({ currentTarget: el }: UIEvent<HTMLElement>) => {
        if (frame.current) return;
        // The event can come after more has arrived, so only a move up means leaving.
        if (el.scrollHeight - el.clientHeight - el.scrollTop < 24) following.current = true;
        else if (el.scrollTop < seen.current - 1) following.current = false;
        seen.current = el.scrollTop;
      },
    },
  };
}
