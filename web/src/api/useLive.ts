import { createContext, useCallback, useContext, useRef, useSyncExternalStore } from "react";
import type { Live, Query, Snapshot } from "./live.ts";

const LiveContext = createContext<Live | null>(null);
export const LiveProvider = LiveContext.Provider;

/** For refresh and edit after a change made on this screen. */
export function useLiveStore() {
  const live = useContext(LiveContext);
  if (!live) throw new Error("this only works in a paired browser");
  return live;
}

/** Shows what the query reads and keeps it up to date. */
export function useLive<T>(query: Query<T>): Snapshot<T> {
  const live = useLiveStore();
  const subscribe = useCallback(
    (listener: () => void) => live.subscribe(query, listener),
    // The key stands for the whole query.
    [live, query.key],
  );
  return useSyncExternalStore(subscribe, () => live.snapshot(query));
}

/** The same for a list of queries that can grow, such as one per account. */
export function useLiveAll<T>(queries: Query<T>[]): Snapshot<T>[] {
  const live = useLiveStore();
  const last = useRef<Snapshot<T>[]>([]);
  const subscribe = useCallback(
    (listener: () => void) => {
      const stops = queries.map((query) => live.subscribe(query, listener));
      return () => stops.forEach((stop) => stop());
    },
    [live, queries.map((query) => query.key).join("\n")],
  );
  return useSyncExternalStore(subscribe, () => {
    const next = queries.map((query) => live.snapshot(query));
    // The same content has to be the same array, or React would render again and again.
    const same = next.length === last.current.length && next.every((snapshot, i) => snapshot === last.current[i]);
    return same ? last.current : (last.current = next);
  });
}
