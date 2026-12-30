import { useEffect, useRef, useState } from "react";
import { useToast } from "./toast.tsx";

export const changedElsewhere = "This was changed elsewhere. Check it and try again.";

/**
 * What someone types in a field that saves when it is left. A new value from
 * elsewhere does not replace the draft, and the draft never replaces that value.
 */
export function useDraft(value: string) {
  const notify = useToast();
  const [draft, setDraft] = useState(value);
  const editing = useRef(false);
  /** The value when the typing began. */
  const base = useRef(value);
  const sent = useRef<string>(undefined);
  // Don't replace a newer draft when an earlier save finishes.
  useEffect(() => {
    if (!editing.current) setDraft(value);
    if (value === sent.current) base.current = value;
  }, [value]);

  /** Ends the typing. */
  function show(text = value) {
    editing.current = false;
    setDraft(text);
  }
  return {
    draft,
    show,
    type(text: string) {
      if (!editing.current) base.current = value;
      editing.current = true;
      setDraft(text);
    },
    /** Shows next and says whether to save it. If the value changed since the typing began, it shows that instead. */
    finish(next: string) {
      const elsewhere = next !== value && base.current !== value;
      if (elsewhere && next !== base.current) notify(changedElsewhere, true);
      show(elsewhere ? value : next);
      if (elsewhere || next === value) return false;
      sent.current = next;
      return true;
    },
  };
}
