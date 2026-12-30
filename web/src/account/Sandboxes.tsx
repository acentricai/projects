import { RefreshCw } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";
import { CallError, explain } from "../api/client.ts";
import { useLive, useLiveStore } from "../api/useLive.ts";
import { BoatMark, Button, useToast } from "../ui/index.ts";
import { boatAccount, rejectedKey, saveBoatKey } from "./boat.ts";
import { BoatKeyForm } from "./BoatKeyForm.tsx";
import "../ui/account-card.css";

const states: Record<string, string> = {
  connected: "Connected",
  disconnected: "Not connected",
  rejected: "Key rejected",
  unavailable: "Couldn’t verify",
};

/** The connection to Boat, where sandboxes run. The key can be replaced, but not removed. */
export function Sandboxes() {
  const live = useLiveStore();
  const notify = useToast();
  const { value: account, error } = useLive(boatAccount);
  const [checking, setChecking] = useState(false);
  const [editing, setEditing] = useState(false);
  const [saving, setSaving] = useState(false);
  const change = useRef<HTMLButtonElement>(null);

  /** Asks Boat again and returns the answer. */
  async function check() {
    setChecking(true);
    const now = await boatAccount.load(AbortSignal.timeout(30_000)).catch(() => undefined);
    if (now) live.edit(boatAccount, () => now);
    else live.refresh(boatAccount);
    setChecking(false);
    return now;
  }
  // An answer from an earlier visit can be old.
  useEffect(() => {
    if (account) void check();
  }, []);

  function close() {
    flushSync(() => setEditing(false));
    change.current?.focus({ preventScroll: true });
  }

  async function save(key: string) {
    if (!account || saving) return;
    setSaving(true);
    try {
      const next = await saveBoatKey(key, account);
      live.edit(boatAccount, () => next);
      close();
      notify("Boat API key updated");
    } catch (error) {
      const code = error instanceof CallError && error.code;
      let conflict = "Use a key from the connected Boat account.";
      // Core also says "conflict" if the connection has changed, and "denied" if the server took over the key.
      if (code === "conflict" || code === "denied") {
        const now = await check();
        if (!now || now.managed || now.revision !== account.revision) {
          close();
          if (code === "conflict") conflict = "The Boat connection changed. Review it and try again.";
        }
      }
      notify(explain(error, { conflict, denied: rejectedKey }), true);
    }
    setSaving(false);
  }

  const busy = checking || (!account && !error);
  return (
    <section aria-labelledby="sandbox-heading">
      <div className="flex between">
        <h2 id="sandbox-heading">Sandbox provider</h2>
        <Button
          kind="ghost"
          size="icon"
          aria-label="Check Boat connection"
          disabled={editing}
          busy={busy}
          onClick={() => void check()}
        >
          {!busy && <RefreshCw />}
        </Button>
      </div>
      <div className="settings-card">
        <div className="settings-row boat-row">
          <div className="flex grow">
            <BoatMark />
            <div className="account-label grow">
              <span>Boat</span>
              {account?.name && (
                <span className="account-identity" title={account.name}>
                  {account.name}
                </span>
              )}
            </div>
          </div>
          <span role="status" className="account-identity">
            {busy ? "Checking…" : account ? (states[account.state] ?? account.state) : "Connection unavailable"}
          </span>
          {account?.managed ? (
            <span className="muted">Managed by server</span>
          ) : (
            account &&
            !editing && (
              <Button ref={change} disabled={busy} onClick={() => setEditing(true)}>
                {account.state === "disconnected" ? "Add key" : "Change key"}
              </Button>
            )
          )}
        </div>
        {editing && <BoatKeyForm busy={saving} save={(key) => void save(key)} cancel={close} />}
      </div>
    </section>
  );
}
