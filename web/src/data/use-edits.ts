import { useEffect, useRef, useState } from "react";
import { CallError, explain } from "../api/client.ts";
import { changedElsewhere, useToast } from "../ui/index.ts";

/**
 * Saves edits of one object, one after the other. Each names the revision that was
 * on screen when it was made. Only this editor's own saves move that on, because
 * leaving a field can start the next save before the last one has ended. A change
 * from elsewhere in between is a conflict and is never overwritten.
 */
export function useEdits<T extends { revision: number }>(value: T | undefined, show: (value: T) => void) {
  const notify = useToast();
  const latest = useRef(value);
  /** From the revision that an own save named to the one that it made. */
  const own = useRef(new Map<number, number>());
  const queue = useRef(Promise.resolve());
  const [saving, setSaving] = useState(0);
  useEffect(() => {
    if (value && value.revision >= (latest.current?.revision ?? 0)) latest.current = value;
  }, [value]);

  function save(message: string, change: (seen: { revision: number }) => Promise<T>) {
    let { revision } = latest.current!;
    setSaving((n) => n + 1);
    const accept = (next: T) => {
      latest.current = next;
      show(next);
    };
    queue.current = queue.current.then(async () => {
      for (let next; (next = own.current.get(revision)); ) revision = next;
      try {
        const next = await change({ revision });
        if (next.revision > revision) own.current.set(revision, next.revision);
        accept(next);
        notify(message);
      } catch (error) {
        if (error instanceof CallError && error.current) accept(error.current as T);
        notify(explain(error, { conflict: changedElsewhere }), true);
      }
      setSaving((n) => n - 1);
    });
  }
  /** settled ends when everything that was started has been saved. */
  return { save, saving: saving > 0, settled: () => queue.current };
}
