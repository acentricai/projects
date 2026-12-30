import { useState } from "react";
import { Button, Input, useToast, WelcomeForm } from "../ui/index.ts";

const keysPage = "https://boat.dev/dashboard?tab=api-keys";

type Props = {
  busy: boolean;
  save: (key: string) => void;
  /** With this it is a row in the settings that replaces a key, instead of a page. */
  cancel?: () => void;
};

/** Takes the key for Boat. Without one, its button opens the page that has them. */
export function BoatKeyForm({ busy, save, cancel }: Props) {
  const [draft, setDraft] = useState("");
  const notify = useToast();
  const key = draft.trim();
  const Form = cancel ? "form" : WelcomeForm;
  return (
    <Form
      className={cancel ? "settings-row boat-key" : undefined}
      onSubmit={(e) => {
        e.preventDefault();
        if (busy) return;
        if (key) save(key);
        else window.open(keysPage, "_blank", "noopener,noreferrer");
      }}
    >
      <Input
        type="password"
        aria-label="Boat API key"
        placeholder={cancel ? "New Boat API key" : "API key"}
        className={cancel ? "settings-field grow" : undefined}
        autoComplete="off"
        autoFocus
        value={draft}
        spellCheck={false}
        readOnly={busy}
        data-dirty={cancel ? true : undefined}
        onKeyDown={(e) => {
          if (e.key === "Escape" && !busy) cancel?.();
        }}
        onChange={(e) => {
          setDraft(e.target.value);
          notify(null);
        }}
      />
      {cancel && (
        <Button kind="ghost" disabled={busy} onClick={cancel}>
          Cancel
        </Button>
      )}
      <Button type="submit" kind="primary" busy={busy}>
        {!key ? "Open Boat" : cancel ? (busy ? "Saving" : "Save key") : busy ? "Connecting" : "Connect"}
      </Button>
    </Form>
  );
}
