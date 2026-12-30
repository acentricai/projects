import { useSyncExternalStore } from "react";

export const settingsPages = ["general", "accounts", "machines", "resources"] as const;
export type SettingsPage = (typeof settingsPages)[number];

export type Route =
  | { at: "manager" }
  | { at: "member"; project: string; member: string }
  /** The draft of a member that does not exist yet. */
  | { at: "new-member"; project: string }
  | { at: "new-project" }
  | { at: "settings"; page: SettingsPage };

const member = /^\/projects\/(pr-[a-z0-9]+)\/members\/(new|mb-[a-z0-9]+)$/;

/** Gateway serves the client at exactly these addresses, and at /pair. Every other one means the Manager. */
export function parseRoute(path: string): Route {
  const [, project, id] = member.exec(path) ?? [];
  if (project && id) return id === "new" ? { at: "new-member", project } : { at: "member", project, member: id };
  if (path === "/new") return { at: "new-project" };
  if (path === "/settings") return { at: "settings", page: "general" };
  const page = settingsPages.find((name) => name !== "general" && path === "/settings/" + name);
  return page ? { at: "settings", page } : { at: "manager" };
}

export function pathOf(route: Route) {
  switch (route.at) {
    case "manager":
      return "/";
    case "member":
      return `/projects/${route.project}/members/${route.member}`;
    case "new-member":
      return `/projects/${route.project}/members/new`;
    case "new-project":
      return "/new";
    case "settings":
      return route.page === "general" ? "/settings" : "/settings/" + route.page;
  }
}

const moved = new EventTarget();

function subscribe(listener: () => void) {
  addEventListener("popstate", listener);
  moved.addEventListener("move", listener);
  return () => {
    removeEventListener("popstate", listener);
    moved.removeEventListener("move", listener);
  };
}

/** The address as the browser has it. */
export const usePath = () => useSyncExternalStore(subscribe, () => location.pathname);

/** Opens a screen. "Create project" remembers where to return to. */
export function navigate(route: Route) {
  const path = pathOf(route);
  if (path === location.pathname) return;
  history.pushState(route.at === "new-project" ? { from: location.pathname } : null, "", path);
  moved.dispatchEvent(new Event("move"));
}

/**
 * Opens a screen in place of the current one in the history. With ifStillAt it
 * does nothing if the person went elsewhere, for example during a slow upload.
 */
export function replaceRoute(route: Route, ifStillAt?: Route) {
  if (ifStillAt && pathOf(ifStillAt) !== location.pathname) return;
  history.replaceState(null, "", pathOf(route));
  moved.dispatchEvent(new Event("move"));
}

/** Leaves "Create project" for the screen before it. */
export function leaveNewProject() {
  const from = (history.state as { from?: string } | null)?.from;
  replaceRoute(parseRoute(from ?? "/"));
}
