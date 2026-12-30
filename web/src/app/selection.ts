import { useSyncExternalStore } from "react";
import type { Route } from "./route.ts";

/** The address wins, then the remembered project, then the first one. */
export function currentProject<P extends { id: string }>(projects: P[], route: Route, remembered: string | null): P | undefined {
  const wanted = "project" in route ? route.project : remembered;
  return projects.find((p) => p.id === wanted) ?? projects[0];
}

const key = "projects-current";
const listeners = new Set<() => void>();
let remembered: string | null | undefined;

function read() {
  if (remembered !== undefined) return remembered;
  try {
    remembered = localStorage.getItem(key);
  } catch {
    remembered = null;
  }
  return remembered;
}

/** Makes a project the current one, now and after a reload. */
export function rememberProject(id: string) {
  remembered = id;
  try {
    localStorage.setItem(key, id);
  } catch {
    // The choice still works in this tab.
  }
  for (const listener of listeners) listener();
}

function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

export const useRememberedProject = () => useSyncExternalStore(subscribe, read);
