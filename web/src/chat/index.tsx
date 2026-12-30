// The door of web-chat: conversations with the Manager and Members. The frame
// uses only what this file exports. Until that piece lands, it is a placeholder.
import { Orbit } from "lucide-react";
import type { ReactNode } from "react";
import type { Route } from "../app/route.ts";
import type { Project } from "../data/projects.ts";

/** The routes that show a conversation. */
export type ChatRoute = Exclude<Route, { at: "settings" } | { at: "new-project" }>;

/** Holds drafts and read marks. It stays while the person visits settings or creates a project. */
export function ChatState({ children }: { children: ReactNode }) {
  return children;
}

/** The part of the sidebar below the project menu: the Manager, then the Members. */
export function Sidebar({ route, open }: { project: Project; route: ChatRoute; visible: boolean; open: (route: Route) => void }) {
  return (
    <button
      type="button"
      className="sidebar-tab flex"
      aria-current={route.at === "manager" ? "page" : undefined}
      onClick={() => open({ at: "manager" })}
    >
      <Orbit aria-hidden="true" />
      Manager
    </button>
  );
}

/** One conversation. It is mounted anew for every address. inert: something covers it. */
export function Chat(_: { project: Project; route: ChatRoute; inert: boolean }): ReactNode {
  return null;
}
