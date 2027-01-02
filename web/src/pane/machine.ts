import { CallError, explain } from "../api/client.ts";

export const timeout = 90_000; // The Machine may need to wake up.
export const retryDelay = 3000;

/**
 * Reads something from a Machine once, and retries only until it succeeds. Every read
 * wakes the Machine, so nothing here may be a live query, which reads again by itself.
 * Returns what stops it.
 */
export function readMachine<T>(read: (signal: AbortSignal) => Promise<T>, loaded: (value: T) => void, delay = 0, failed?: (error: string) => void) {
  const controller = new AbortController();
  const { signal } = controller;
  let timer: number;
  async function attempt() {
    let value: T;
    try {
      value = await read(signal);
    } catch (err) {
      if (signal.aborted) return;
      failed?.(explain(err));
      if (err instanceof CallError && ["busy", "offline", "timeout", "unreachable", "unavailable"].includes(err.code))
        timer = window.setTimeout(attempt, retryDelay);
      return;
    }
    if (!signal.aborted) loaded(value);
  }
  if (delay) timer = window.setTimeout(attempt, delay);
  else void attempt();
  return () => {
    controller.abort();
    clearTimeout(timer);
  };
}
