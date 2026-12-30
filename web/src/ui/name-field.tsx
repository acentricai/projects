import { useRef } from "react";
import { Input } from "./input.tsx";
import { useToast } from "./toast.tsx";
import { useDraft } from "./use-draft.ts";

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
  const { draft, type, show, finish } = useDraft(name);
  const reverting = useRef(false);

  function leave() {
    if (reverting.current) {
      reverting.current = false;
      return show();
    }
    const next = draft.trim();
    if (!next) {
      notify(missing, true);
      return show();
    }
    if (!owner && new TextEncoder().encode(next).length > 256)
      return notify("That project name is too long. Try a shorter one.", true);
    if (finish(next)) onSave(next);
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
      onChange={(e) => type(e.target.value)}
      onBlur={leave}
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
