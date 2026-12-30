import { useLayoutEffect, useRef, type ComponentProps } from "react";
import { cx } from "./cx.ts";

/** Scrolls, and fades out at the edges that hide something. */
export function ScrollFade({
  axis = "y",
  className,
  ...props
}: ComponentProps<"div"> & { axis?: "x" | "y" }) {
  const ref = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const el = ref.current!,
      x = axis === "x";
    function sync() {
      const start = x ? el.scrollLeft : el.scrollTop,
        end = x
          ? el.scrollWidth - el.clientWidth
          : el.scrollHeight - el.clientHeight;
      el.dataset.top = String(start > 1);
      el.dataset.bottom = String(end - start > 1);
    }
    const ro = new ResizeObserver(sync),
      observe = () => {
        ro.disconnect();
        ro.observe(el);
        Array.from(el.children).forEach((c) => ro.observe(c));
        sync();
      };
    const mo = new MutationObserver(observe);
    mo.observe(el, { childList: true });
    observe();
    el.addEventListener("scroll", sync, { passive: true });
    return () => {
      ro.disconnect();
      mo.disconnect();
      el.removeEventListener("scroll", sync);
    };
  }, [axis]);
  return (
    <div
      {...props}
      ref={ref}
      className={cx("ade-scroll", className)}
      data-axis={axis}
    />
  );
}
