import { LoaderCircle } from "lucide-react";
import type { ComponentProps } from "react";
import { cx } from "./cx.ts";

export function Button({
  kind = "outline",
  size = "normal",
  className,
  busy,
  ...p
}: ComponentProps<"button"> & {
  kind?: "primary" | "outline" | "ghost" | "soft" | "danger" | "chip";
  size?: "small" | "normal" | "large" | "icon";
  busy?: boolean;
}) {
  return (
    <button
      type="button"
      {...p}
      disabled={p.disabled || busy}
      className={cx("ade-btn", kind, size, className)}
    >
      {busy && <LoaderCircle className="spin" />}
      {p.children}
    </button>
  );
}
