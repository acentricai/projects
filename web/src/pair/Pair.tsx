import { Eye, EyeOff } from "lucide-react";
import { useRef, useState } from "react";
import { Button, Input, useToast, Welcome, WelcomeForm } from "../ui/index.ts";
import { CallError, explain } from "../api/client.ts";
import { pair, readSession, type Device } from "../api/session.ts";
import { readKey, ready } from "./key.ts";
import "./pair.css";

export function Pair({
  initial,
  suggested,
  returning,
  onPaired,
}: {
  initial: string;
  suggested: string;
  returning: boolean;
  onPaired: (device: Device) => void;
}) {
  const notify = useToast();
  const field = useRef<HTMLInputElement>(null);
  const [value, setValue] = useState(initial);
  const [visible, setVisible] = useState(false);
  const key = readKey(value);
  const [name, setName] = useState(suggested);
  const [busy, setBusy] = useState(false);
  const [refusal, setRefusal] = useState<string>();

  function refuse(message: string) {
    setRefusal(message);
    notify(message, true);
    field.current?.focus();
    field.current?.select();
  }

  async function connect() {
    if (busy || !value.trim() || !name.trim()) return;
    if (refusal) return refuse(refusal);
    if (!ready(key))
      return refuse("Paste the complete pairing key or pairing link.");
    setVisible(false);
    notify(null);
    setBusy(true);
    try {
      try {
        await pair(key, name.trim());
      } catch (err) {
        if (!(err instanceof CallError && err.code === "already_paired"))
          throw err;
      }
      // Check that the browser actually kept the HttpOnly cookie.
      onPaired(await readSession());
    } catch (err) {
      if (err instanceof CallError && err.code === "invalid_key") return refuse(err.message);
      notify(explain(err, { signed_out: "Allow cookies, then get a new key." }), true);
    } finally {
      setBusy(false);
    }
  }

  return (
    <Welcome
      title={returning ? "Welcome back" : "Welcome to Projects"}
      state={busy ? "busy" : undefined}
    >
      <WelcomeForm
        onSubmit={(e) => {
          e.preventDefault();
          void connect();
        }}
      >
        <Input
          ref={field}
          className="pairing-key"
          type={visible ? "text" : "password"}
          autoFocus
          aria-label="Pairing key"
          aria-invalid={!!refusal}
          placeholder="Paste a key or pairing link"
          autoComplete="one-time-code"
          autoCapitalize="none"
          spellCheck={false}
          value={value}
          readOnly={busy}
          onChange={(e) => {
            setValue(e.target.value);
            if (!e.target.value) setVisible(false);
            setRefusal(undefined);
            notify(null);
          }}
        />
        {value && (
          <Button
            className="key-visibility"
            kind="ghost"
            size="icon"
            aria-label={visible ? "Hide key" : "Show key"}
            disabled={busy}
            onMouseDown={(e) => e.preventDefault()}
            onClick={() => setVisible(!visible)}
          >
            {visible ? <EyeOff /> : <Eye />}
          </Button>
        )}
        <Button
          type="submit"
          kind="primary"
          busy={busy}
          disabled={!value.trim() || !name.trim()}
        >
          {busy ? "Connecting" : "Connect"}
        </Button>
        <label className="device-name">
          Pairing as
          <input
            aria-label="Device name"
            value={name}
            maxLength={100}
            readOnly={busy}
            onChange={(e) => setName(e.target.value)}
          />
        </label>
      </WelcomeForm>
    </Welcome>
  );
}
