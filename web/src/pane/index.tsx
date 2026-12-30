// The door of web-pane: the terminal and browser beside the Manager. The frame
// uses only what this file exports. Until that piece lands, it is a placeholder.
import type { ReactNode } from "react";
import type { Project } from "../data/projects.ts";

/** Only on the Manager's screen, and mounted anew for every project. blocked: something covers it. */
export function Pane(_: { project: Project; blocked: boolean }): ReactNode {
  return null;
}
