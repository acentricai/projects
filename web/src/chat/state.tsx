import { createContext, useCallback, useContext, useEffect, useState, useSyncExternalStore, type ReactNode } from "react";
import type { Choice } from "../api/generated.ts";
import { useLive } from "../api/useLive.ts";
import { projectList } from "../data/projects.ts";
import { openMailbox, type Mailbox } from "./history.ts";

/** What the person has not sent yet. A reload loses only the files. */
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

const prefix = "projects-draft/";

/** Forgets the drafts that this tab has saved, except those of these projects. */
export function forgetDrafts(except: string[] = []) {
  try {
    for (const key of Object.keys(sessionStorage))
      if (key.startsWith(prefix) && !except.includes(key.slice(prefix.length).split("/")[0]!)) sessionStorage.removeItem(key);
  } catch {
    // Then nothing was saved either.
  }
}

function readDraft(key: string): Draft {
  try {
    return JSON.parse(sessionStorage.getItem(prefix + key) ?? "{}") as Draft;
  } catch {
    return {};
  }
}

function saveDraft(key: string, { text, files, choice, before, attempt }: Draft) {
  try {
    if (!text && !choice) return sessionStorage.removeItem(prefix + key);
    // The files themselves cannot be kept. Once all are uploaded, the attempt does not need them.
    const complete = attempt && attempt.attachments.length >= (files?.length ?? 0);
    const rest: Draft = { text, choice, before, attempt: complete ? attempt : undefined };
    sessionStorage.setItem(prefix + key, JSON.stringify(rest));
  } catch {
    // It still lasts until a reload.
  }
}

/** Drafts and conversations of this tab, by project and member. "new" is the draft of a member that does not exist yet. */
class ChatStore {
  #drafts = new Map<string, Draft>();
  #mailboxes = new Map<string, Mailbox>();
  #listeners = new Set<() => void>();
  /** Off once the person has left, because an upload can end later. */
  saving = true;

  subscribe = (listener: () => void) => {
    this.#listeners.add(listener);
    return () => void this.#listeners.delete(listener);
  };
  draft = (key: string) => {
    let draft = this.#drafts.get(key);
    if (!draft) this.#drafts.set(key, (draft = readDraft(key)));
    return draft;
  };
  update(key: string, change: Draft) {
    const draft = { ...this.draft(key), ...change };
    this.#drafts.set(key, draft);
    if (this.saving) saveDraft(key, draft);
    for (const listener of this.#listeners) listener();
  }

  /** Forgets what belongs to projects that are gone. */
  keep(projects: string[]) {
    for (const map of [this.#drafts, this.#mailboxes])
      for (const key of map.keys()) if (!projects.includes(key.split("/")[0]!)) map.delete(key);
    forgetDrafts(projects);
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
  useEffect(() => {
    store.saving = true;
    return () => {
      store.saving = false;
    };
  }, [store]);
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
