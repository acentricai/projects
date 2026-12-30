import { useEffect, useRef, useState } from "react";
import { CallError, explain } from "../api/client.ts";
import { useToast } from "../ui/index.ts";

/**
 * Saves edits of one object, one after the other. Leaving a field can start the
 * next save before the last one has ended, and each must name the revision that
 * the one before it left behind.
 */
export function useEdits<T extends { revision: number }>(value: T | undefined, show: (value: T) => void) {
  const notify = useToast();
  const latest = useRef(value);
  const queue = useRef(Promise.resolve());
  const [saving, setSaving] = useState(0);
  useEffect(() => {
    if (value && value.revision >= (latest.current?.revision ?? 0)) latest.current = value;
  }, [value]);

  function save(message: string, change: (now: T) => Promise<T>) {
    setSaving((n) => n + 1);
    const accept = (next: T) => {
      latest.current = next;
      show(next);
    };
    queue.current = queue.current.then(async () => {
      try {
        accept(await change(latest.current!));
        notify(message);
      } catch (error) {
        if (error instanceof CallError && error.current) accept(error.current as T);
        notify(explain(error, { conflict: "This was changed elsewhere. Check it and try again." }), true);
      }
      setSaving((n) => n - 1);
    });
  }
  /** settled ends when everything that was started has been saved. */
  return { save, saving: saving > 0, settled: () => queue.current };
}
