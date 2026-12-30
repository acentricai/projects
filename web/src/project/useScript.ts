import { useEffect, useRef, useState } from "react";
import { explain } from "../api/client.ts";
import type { Query } from "../api/live.ts";
import { useLive, useLiveStore } from "../api/useLive.ts";
import { useToast } from "../ui/index.ts";

// A script has its own revision while being edited. Don't advance that base
// on a read from another tab: a subsequent save must detect the conflict.
export function useScript<T extends { revision: number; script: string }>(query: Query<T>) {
  const live = useLiveStore();
  const { value, error } = useLive(query);
  const notify = useToast();
  const [problem, setProblem] = useState<{ field: string; message: string }>();
  const [draft, setDraft] = useState<string>();
  const saved = useRef(value);
  const queue = useRef(Promise.resolve());
  const [pending, setPending] = useState(0);

  useEffect(() => {
    if (pending || (draft !== undefined && draft !== value?.script)) return;
    saved.current = value;
    if (draft !== undefined) setDraft(undefined);
  }, [value, draft, pending]);

  function enqueue(field: string, change: (before: T) => Promise<T | undefined>) {
    setPending((n) => n + 1);
    queue.current = queue.current.then(async () => {
      try {
        if (!saved.current) return;
        const next = await change(saved.current);
        if (!next) return;
        saved.current = next;
        live.edit(query, (prior) => (prior && prior.revision > next.revision ? prior : next));
        setDraft((text) => (text === next.script ? undefined : text));
        setProblem((old) => old?.field === field ? undefined : old);
      } catch (e) {
        const message = explain(e, {
          conflict: "The project changed elsewhere. Copy your edits before reloading.",
        });
        setProblem({ field, message });
        notify(message, true);
        live.refresh(query);
      } finally {
        setPending((n) => n - 1);
      }
    });
  }

  function reload() {
    setDraft(undefined);
    setProblem(undefined);
    live.refresh(query);
  }

  return {
    view: value, script: draft ?? value?.script ?? "", setDraft, enqueue,
    problem: problem?.message || (error && explain(error)), pending, reload,
  };
}
