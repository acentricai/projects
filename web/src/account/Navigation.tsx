import { Box, Laptop, Layers, Search, Settings } from "lucide-react";
import { useState } from "react";
import { flushSync } from "react-dom";
import { GitHubMark } from "../ui/index.ts";

const sections = [
  {
    id: "accounts",
    label: "Accounts",
    keywords: "providers chatgpt codex claude antigravity compaction",
    Icon: Layers,
  },
  { id: "sandboxes", label: "Sandboxes", keywords: "boat api key", Icon: Box },
  { id: "machines", label: "Machines", keywords: "personal computer macos linux laptop connect", Icon: Laptop },
  { id: "github", label: "GitHub", keywords: "git repositories organization access", Icon: GitHubMark },
] as const;

export type Page = "general" | (typeof sections)[number]["id"];

/** What the search finds on the General page. */
const fields = [
  { name: "Avatar", target: "#owner-upload" },
  { name: "Display name", target: "#owner-name" },
  { name: "Theme", target: 'input[name="theme"]:checked' },
  { name: "Connected devices", target: "#pair-device" },
  { name: "Pairing key", target: "#pair-device" },
  { name: "Sign out", target: "#owner-logout" },
];

/** The list of pages with its search, or tabs on a phone. */
export function Navigation({ page, select }: { page: Page; select: (page: Page) => void }) {
  const [query, setQuery] = useState("");
  const value = query.trim().toLowerCase();
  const found = value ? fields.filter(({ name }) => name.toLowerCase().includes(value)) : [];
  const general = "general".includes(value) || found.length > 0;
  const matches = sections.filter(({ id, keywords }) => id.includes(value) || keywords.includes(value));
  const first = general ? "general" : matches[0]?.id;

  function show(next: Page, target = "#account-page") {
    setQuery("");
    // The field can be on another page, which has to be there before the focus.
    flushSync(() => select(next));
    const element = document.querySelector<HTMLElement>(target);
    element?.scrollIntoView({ block: "nearest" });
    element?.focus({ preventScroll: true });
  }

  return (
    <div className="account-side">
      <label className="account-search flex">
        <Search aria-hidden="true" />
        <input
          id="account-search"
          aria-label="Search settings"
          placeholder="Search"
          autoComplete="off"
          spellCheck={false}
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Escape") setQuery("");
            if (e.key !== "Enter" || !value || !first) return;
            e.preventDefault();
            show(first, found[0]?.target);
          }}
        />
        {!query && <kbd>/</kbd>}
      </label>
      <nav aria-label="Account settings">
        {general && (
          <>
            <button
              type="button"
              className="flex"
              aria-current={page === "general" ? "page" : undefined}
              onClick={() => show("general")}
            >
              <Settings aria-hidden="true" />
              General
            </button>
            {found.map(({ name, target }) => (
              <button key={name} type="button" className="account-match" onClick={() => show("general", target)}>
                {name}
              </button>
            ))}
          </>
        )}
        {matches.map(({ id, label, Icon }) => (
          <button
            key={id}
            type="button"
            className="flex"
            aria-current={page === id ? "page" : undefined}
            onClick={() => show(id)}
          >
            <Icon aria-hidden="true" />
            {label}
          </button>
        ))}
        {!first && <p role="status">No settings found</p>}
      </nav>
    </div>
  );
}
