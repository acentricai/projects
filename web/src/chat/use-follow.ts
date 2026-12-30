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

  const stop = () => {
    cancelAnimationFrame(frame.current);
    frame.current = 0;
  };
  function glide() {
    const el = content.current?.parentElement;
    if (!el || frame.current) return;
    const end = () => el.scrollHeight - el.clientHeight;
    let from = el.scrollTop;
    let target = end();
    // Sizes are rounded, so a pixel short still counts as the end.
    if (target - from < 2) return;
    // Zero when motion is reduced.
    const speed = Number(getComputedStyle(el).getPropertyValue("--speed"));
    let start = performance.now();
    const step = (time: number) => {
      // More arrived on the way: ease to the new end from here.
      if (end() > target + 1) {
        from = el.scrollTop;
        start = time;
      }
      target = end();
      const t = speed ? (time - start) / (glideMs * speed) : 1;
      const eased = t >= 1 ? 1 : 1 - 2 ** (-10 * Math.max(0, t));
      el.scrollTop = from + (target - from) * eased;
      frame.current = t >= 1 ? 0 : requestAnimationFrame(step);
    };
    frame.current = requestAnimationFrame(step);
  }

  useLayoutEffect(() => {
    const el = content.current?.parentElement;
    if (!on || !el) return;
    // Start at the end, then glide.
    if (!placed.current) el.scrollTop = el.scrollHeight;
    else if (following.current) glide();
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
      if (on) glide();
    },
    handlers: {
      onWheel: stop,
      onTouchMove: stop,
      onScroll: ({ currentTarget: el }: UIEvent<HTMLElement>) => {
        if (frame.current) return;
        following.current =
          el.scrollHeight - el.clientHeight - el.scrollTop < 24;
      },
    },
  };
}
