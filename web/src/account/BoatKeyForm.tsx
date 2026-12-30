import { useState } from "react";
import { Button, Input, useToast, WelcomeForm } from "../ui/index.ts";

const keysPage = "https://boat.dev/dashboard?tab=api-keys";

/** Takes the key for Boat. Without one, its button opens the page that has them. */
export function BoatKeyForm({ busy, save }: { busy: boolean; save: (key: string) => void }) {
  const [draft, setDraft] = useState("");
  const notify = useToast();
  const key = draft.trim();
  return (
    <WelcomeForm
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
        placeholder="API key"
        autoComplete="off"
        autoFocus
        value={draft}
        spellCheck={false}
        readOnly={busy}
        onChange={(e) => {
          setDraft(e.target.value);
          notify(null);
        }}
      />
      <Button type="submit" kind="primary" busy={busy}>
        {!key ? "Open Boat" : busy ? "Connecting" : "Connect"}
      </Button>
    </WelcomeForm>
  );
}
