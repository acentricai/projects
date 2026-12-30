import type { ComponentProps } from "react";
import { cx } from "./cx.ts";

export function Input(p: ComponentProps<"input">) {
  return <input {...p} className={cx("ade-input", p.className)} />;
}
