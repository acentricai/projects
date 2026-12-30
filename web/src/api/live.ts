import { CallError, readChangeHeader } from "./client.ts";

/** Something that may be different now. An empty id means any object of the kind. */
export type Signal<Kind extends string = string> = { kind: Kind; id: string; project?: string };

/** Something shown on screen and how to read it. The same key means the same data. */
export type Query<T> = {
  key: string;
  load: (signal: AbortSignal) => Promise<T>;
  /** Whether a signal can make what was read out of date. */
  changedBy: (signal: Signal) => boolean;
  /** Minimum wait in ms before rereading after a signal. */
  coalesce?: number;
};

/** An error with a value means that the value may be old. */
export type Snapshot<T> = { value?: T; error?: CallError };

type Entry = {
  query: Query<unknown>;
  snapshot: Snapshot<unknown>;
  listeners: Set<() => void>;
  stale: boolean;
  urgent: boolean;
  reading: boolean;
  edits: number;
  /** Projects-Change header of the last completed read, if every call carried one. */
  asOf?: number;
  /** Stream head to check once an in-flight read completes. */
  reconcileAt?: number;
  retry?: ReturnType<typeof setTimeout>;
  wait?: ReturnType<typeof setTimeout>;
};

const retryAfter = 3000;
const refreshEvery = 60_000;
/** Trying again soon does not help against these. */
const lasting = new Set<string>(["not_found", "denied", "invalid", "signed_out"]);

/**
 * Keeps what is on screen equal to what Core has. Nothing here relies on one
 * signal arriving: a signal only makes a read happen sooner. Everything on
 * screen is also read again when a stream connects, when the page comes back
 * into view, and every minute.
 */
export class Live {
  #entries = new Map<string, Entry>();
  #closing = new AbortController();
  #visible: () => boolean;
  #timer: ReturnType<typeof setInterval>;

  constructor(visible: () => boolean = () => true) {
    this.#visible = visible;
    this.#timer = setInterval(() => this.refreshAll(), refreshEvery);
  }

  snapshot<T>(query: Query<T>): Snapshot<T> {
    return this.#entry(query).snapshot as Snapshot<T>;
  }

  /** Keeps the query up to date until the returned function is called. */
  subscribe<T>(query: Query<T>, listener: () => void) {
    const entry = this.#entry(query);
    const first = entry.listeners.size === 0;
    entry.query = query as Query<unknown>;
    entry.listeners.add(listener);
    if (entry.stale) {
      if (first) entry.urgent = true;
      this.#schedule(entry);
    }
    return () => {
      entry.listeners.delete(listener);
      if (entry.listeners.size) return;
      clearTimeout(entry.retry);
      clearTimeout(entry.wait);
      entry.wait = undefined;
    };
  }

  /** Reads again, also if a read that began earlier is still running. */
  refresh<T>(query: Query<T>) {
    this.#invalidate(this.#entry(query), true);
  }

  /** Stores an already-fetched value as the initial snapshot without refetching it at once. */
  seed<T>(query: Query<T>, value: T) {
    const entry = this.#entry(query);
    if (entry.snapshot.value !== undefined || entry.reading) return;
    entry.snapshot = { value };
    entry.stale = false;
  }

  /** Updates a cached snapshot in place without triggering a read. */
  patch<T>(query: Query<T>, change: (value: T | undefined) => T | undefined) {
    const entry = this.#entries.get(query.key);
    if (!entry || entry.snapshot.value === undefined) return;
    this.#show(entry, { ...entry.snapshot, value: change(entry.snapshot.value as T) });
  }

  /** Shows the result of a change at once. Reads that began earlier are ignored. */
  edit<T>(query: Query<T>, change: (value: T | undefined) => T | undefined) {
    const entry = this.#entry(query);
    entry.edits++;
    this.#show(entry, { value: change(entry.snapshot.value as T | undefined) });
    this.#invalidate(entry, true);
  }

  signal(signal: Signal) {
    for (const entry of this.#entries.values()) if (entry.query.changedBy(signal)) this.#invalidate(entry, false);
  }

  /** Reads everything on screen again. certain: something was missed, so a running read is not enough. */
  refreshAll({ certain = false, match }: { certain?: boolean; match?: (query: Query<unknown>) => boolean } = {}) {
    for (const entry of this.#entries.values()) {
      if (match && !match(entry.query)) continue;
      if (certain || !entry.reading) this.#invalidate(entry, true);
    }
  }

  /**
   * Reconciles reads that began before a stream's first handshake at head.
   * Reads whose response carried Projects-Change >= head are kept unless
   * mustRefresh flags them (for example queries that receive unnumbered hints);
   * reads without a cursor or older than head reread at once.
   */
  reconcile(
    head: number,
    { match, mustRefresh }: { match?: (query: Query<unknown>) => boolean; mustRefresh?: (query: Query<unknown>) => boolean } = {},
  ) {
    for (const entry of this.#entries.values()) {
      if (match && !match(entry.query)) continue;
      const always = mustRefresh?.(entry.query) ?? false;
      if (entry.reading) {
        if (always) this.#invalidate(entry, true);
        else entry.reconcileAt = Math.max(entry.reconcileAt ?? -1, head);
        continue;
      }
      if (entry.stale) continue;
      if (always || entry.asOf === undefined || entry.asOf < head) this.#invalidate(entry, true);
    }
  }

  close() {
    clearInterval(this.#timer);
    for (const entry of this.#entries.values()) {
      clearTimeout(entry.retry);
      clearTimeout(entry.wait);
      entry.wait = undefined;
    }
    this.#closing.abort();
  }

  #entry<T>(query: Query<T>): Entry {
    let entry = this.#entries.get(query.key);
    if (!entry) {
      entry = { query: query as Query<unknown>, snapshot: {}, listeners: new Set(), stale: true, urgent: false, reading: false, edits: 0 };
      this.#entries.set(query.key, entry);
    }
    return entry;
  }

  #invalidate(entry: Entry, urgent: boolean) {
    entry.stale = true;
    if (urgent) entry.urgent = true;
    this.#schedule(entry);
  }

  #schedule(entry: Entry) {
    if (entry.reading || !entry.listeners.size || !this.#visible() || this.#closing.signal.aborted) return;
    const wait = entry.urgent ? 0 : (entry.query.coalesce ?? 0);
    if (wait > 0 && entry.snapshot.value !== undefined) {
      if (entry.wait === undefined) {
        entry.wait = setTimeout(() => {
          entry.wait = undefined;
          this.#read(entry);
        }, wait);
      }
      return;
    }
    clearTimeout(entry.wait);
    entry.wait = undefined;
    this.#read(entry);
  }

  #show(entry: Entry, snapshot: Snapshot<unknown>) {
    entry.snapshot = snapshot;
    for (const listener of entry.listeners) listener();
  }

  // One read at a time per query. If something changes meanwhile, one more follows.
  async #read(entry: Entry) {
    if (entry.reading || !entry.listeners.size || !this.#visible() || this.#closing.signal.aborted) return;
    clearTimeout(entry.retry);
    clearTimeout(entry.wait);
    entry.wait = undefined;
    entry.stale = false;
    entry.urgent = false;
    entry.reading = true;
    entry.reconcileAt = undefined;
    const edits = entry.edits;
    const controller = new AbortController();
    const onClose = () => controller.abort();
    this.#closing.signal.addEventListener("abort", onClose, { once: true });
    let next: Snapshot<unknown>;
    let again = false;
    let asOf: number | undefined;
    let signedOut = false;
    try {
      next = { value: await entry.query.load(controller.signal) };
      asOf = readChangeHeader(controller.signal);
    } catch (reason) {
      const error = reason instanceof CallError ? reason : new CallError("internal", "This couldn’t be shown. Try again.");
      // An object that is gone must not stay on screen.
      next = error.code === "not_found" ? { error } : { value: entry.snapshot.value, error };
      again = !lasting.has(error.code);
      signedOut = error.code === "signed_out";
    } finally {
      this.#closing.signal.removeEventListener("abort", onClose);
    }
    const reconcileAt = entry.reconcileAt;
    entry.reconcileAt = undefined;
    entry.reading = false;
    if (this.#closing.signal.aborted) return;
    if (edits === entry.edits) {
      entry.asOf = asOf;
      this.#show(entry, next);
    }
    if (!entry.stale && reconcileAt !== undefined && !signedOut && (asOf === undefined || asOf < reconcileAt)) {
      entry.stale = true;
      entry.urgent = true;
    }
    if (entry.stale) return void this.#schedule(entry);
    if (!again) return;
    entry.stale = true;
    if (entry.listeners.size) entry.retry = setTimeout(() => this.#read(entry), retryAfter);
  }
}
