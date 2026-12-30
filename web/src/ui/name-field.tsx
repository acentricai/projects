import { useEffect, useRef, useState } from "react";
import { Input } from "./input.tsx";
import { useToast } from "./toast.tsx";

/** Saves on Enter and when it is left. */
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
  // Don't replace a newer draft when an earlier save finishes.
  useEffect(() => {
    if (!editing.current) setDraft(name);
  }, [name]);

  function finish() {
    editing.current = false;
    const next = draft.trim();
    if (reverting.current) {
      reverting.current = false;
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
    if (next !== name) onSave(next);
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
