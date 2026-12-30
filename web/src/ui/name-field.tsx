import { useEffect, useRef, useState } from "react";
import { Input } from "./input.tsx";
import { useToast } from "./toast.tsx";

export const changedElsewhere = "This was changed elsewhere. Check it and try again.";

/**
 * Saves on Enter and when it is left. If the name was changed elsewhere since the
 * typing began, it shows that name instead of replacing it.
 */
export function NameField({
  id,
  name,
  missing,
  owner = false,
  onSave,
}: {
  id: string;
  name: string;
  /** What to say if it is empty. */
  missing: string;
  owner?: boolean;
  /** If this fails, the field keeps what was typed, to try again. */
  onSave: (name: string) => void;
}) {
  const notify = useToast();
  const [draft, setDraft] = useState(name);
  const reverting = useRef(false);
  const editing = useRef(false);
  /** The name when the typing began. */
  const base = useRef(name);
  const sent = useRef<string>(undefined);
  // Don't replace a newer draft when an earlier save finishes.
  useEffect(() => {
    if (!editing.current) setDraft(name);
    if (name === sent.current) base.current = name;
  }, [name]);

  function finish() {
    editing.current = false;
    const next = draft.trim();
    if (reverting.current) {
      reverting.current = false;
      return setDraft(name);
    }
    if (next !== name && base.current !== name) {
      if (next !== base.current) notify(changedElsewhere, true);
      return setDraft(name);
    }
    if (!next) {
      notify(missing, true);
      return setDraft(name);
    }
    if (!owner && new TextEncoder().encode(next).length > 256) {
      notify("That project name is too long. Try a shorter one.", true);
      return;
    }
    setDraft(next);
    if (next === name) return;
    sent.current = next;
    onSave(next);
  }

  return (
    <Input
      id={id}
      className="settings-field"
      value={draft}
      maxLength={owner ? 100 : 256}
      autoComplete="off"
      spellCheck={false}
      data-dirty={draft !== name || undefined}
      onChange={(e) => {
        if (!editing.current) base.current = name;
        editing.current = true;
        setDraft(e.target.value);
      }}
      onBlur={finish}
      onKeyDown={(e) => {
        if (e.nativeEvent.isComposing) return;
        if (e.key === "Enter") e.currentTarget.blur();
        if (e.key !== "Escape" || draft === name) return;
        reverting.current = true;
        e.currentTarget.blur();
      }}
    />
  );
}
