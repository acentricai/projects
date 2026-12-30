import { createContext, useCallback, useContext, useSyncExternalStore } from "react";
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
