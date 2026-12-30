import { useSyncExternalStore } from "react";

export type Theme = "light" | "dark" | "system";

const key = "projects-theme";
const system = matchMedia("(prefers-color-scheme: light)");
const listeners = new Set<() => void>();

function read(): Theme {
  try {
    const saved = localStorage.getItem(key);
    if (saved === "light" || saved === "system") return saved;
  } catch {
    // The local choice can still work in this tab.
  }
  return "dark";
}

let choice = read();
function apply() {
  const resolved =
    choice === "system" ? (system.matches ? "light" : "dark") : choice;
  document.documentElement.dataset.theme = resolved;
  document
    .querySelector('meta[name="theme-color"]')
    ?.setAttribute("content", resolved === "light" ? "#ffffff" : "#0a0a0a");
  for (const listener of listeners) listener();
}

// Apply the saved choice before the first React render, including on pairing.
apply();
system.addEventListener("change", () => {
  if (choice === "system") apply();
});
window.addEventListener("storage", (event) => {
  if (event.key !== key && event.key !== null) return;
  choice = read();
  apply();
});

export function setTheme(theme: Theme) {
  choice = theme;
  try {
    localStorage.setItem(key, choice);
  } catch {
    // Storage can be unavailable in a private window.
  }
  apply();
}

function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

export function useTheme() {
  return useSyncExternalStore(subscribe, () => choice);
}
