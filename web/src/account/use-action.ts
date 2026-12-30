import { useState } from "react";
import { explain } from "../api/client.ts";
import type { Query } from "../api/live.ts";
import { useLiveStore } from "../api/useLive.ts";
import { useToast } from "../ui/index.ts";

/** Runs one action at a time, says why it failed, and then shows what Core has now. */
export function useAction(...shown: Query<unknown>[]) {
  const live = useLiveStore();
  const notify = useToast();
  const [busy, setBusy] = useState(false);

  /** Whether it worked. words are the texts for failures, by code. */
  async function run(action: () => Promise<unknown>, words?: Parameters<typeof explain>[1]) {
    if (busy) return false;
    notify(null);
    setBusy(true);
    let done = true;
    try {
      await action();
    } catch (error) {
      done = false;
      notify(explain(error, words), true);
    }
    // Buttons wait for the answer, so that nobody starts the same thing twice.
    await Promise.allSettled(
      shown.map(async (query) => {
        const value = await query.load(AbortSignal.timeout(10_000));
        live.edit(query, () => value);
      }),
    );
    setBusy(false);
    return done;
  }
  return { busy, run };
}
export type Run = ReturnType<typeof useAction>["run"];
