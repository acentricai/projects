import { createContext, useCallback, useContext, useEffect, useState, useSyncExternalStore, type ReactNode } from "react";
import type { Choice } from "../api/generated.ts";
import { useLive } from "../api/useLive.ts";
import { projectList } from "../data/projects.ts";
import { openMailbox, type Mailbox } from "./history.ts";

/** What the person has not sent yet. A reload loses it. */
export type Draft = {
  text?: string;
  files?: File[];
  /** The model picked for this message, and the one that it replaces. */
  choice?: Choice;
  before?: Choice;
  sending?: boolean;
  /** A failed attempt. Sending the same again uses its key and its uploads. */
  attempt?: { key: string; attachments: string[] };
};

const empty: Draft = {};

/** Drafts and conversations of this tab, by project and member. "new" is the draft of a member that does not exist yet. */
class ChatStore {
  #drafts = new Map<string, Draft>();
  #mailboxes = new Map<string, Mailbox>();
  #listeners = new Set<() => void>();

  subscribe = (listener: () => void) => {
    this.#listeners.add(listener);
    return () => void this.#listeners.delete(listener);
  };
  draft = (key: string) => this.#drafts.get(key) ?? empty;
  update(key: string, change: Draft) {
    this.#drafts.set(key, { ...this.draft(key), ...change });
    for (const listener of this.#listeners) listener();
  }

  /** Forgets what belongs to projects that are gone. */
  keep(projects: string[]) {
    for (const map of [this.#drafts, this.#mailboxes])
      for (const key of map.keys()) if (!projects.includes(key.split("/")[0]!)) map.delete(key);
  }

  mailbox(project: string, member: string) {
    const key = project + "/" + member;
    let mailbox = this.#mailboxes.get(key);
    if (!mailbox) this.#mailboxes.set(key, (mailbox = openMailbox(project, member)));
    return mailbox;
  }
}

const Store = createContext<ChatStore | null>(null);

/** Holds drafts and conversations. It stays while the person visits settings or creates a project. */
export function ChatState({ children }: { children: ReactNode }) {
  const [store] = useState(() => new ChatStore());
  const { value: projects } = useLive(projectList);
  useEffect(() => {
    if (projects) store.keep(projects.map(({ id }) => id));
  }, [store, projects]);
  return <Store.Provider value={store}>{children}</Store.Provider>;
}

function useStore() {
  const store = useContext(Store);
  if (!store) throw new Error("a conversation needs ChatState around it");
  return store;
}

export const useMailbox = (project: string, member: string) => useStore().mailbox(project, member);

export function useDraft(project: string, member: string) {
  const store = useStore();
  const key = project + "/" + member;
  const draft = useSyncExternalStore(store.subscribe, () => store.draft(key));
  // Also works after the person went to another conversation, for a slow upload.
  const update = useCallback((change: Draft) => store.update(key, change), [store, key]);
  return [draft, update] as const;
}
