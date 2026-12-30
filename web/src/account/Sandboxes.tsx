import { RefreshCw } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";
import { CallError, explain } from "../api/client.ts";
import type { BoatAccount } from "../api/generated.ts";
import { useLive, useLiveStore } from "../api/useLive.ts";
import { BoatMark, Button, useToast } from "../ui/index.ts";
import { boatAccount, rejectedKey, saveBoatKey } from "./boat.ts";
import { BoatKeyForm } from "./BoatKeyForm.tsx";
import "../ui/account-card.css";

const connectionChanged = "The Boat connection changed. Review it and try again.";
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
  /** The connection that the open form replaces the key of. */
  const [editing, setEditing] = useState<BoatAccount>();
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

  // The connection can change while someone fetches a key. The form closes then,
  // because it would replace a key that nobody has seen here.
  const outdated = !!editing && !!account && (account.managed || account.revision !== editing.revision);
  useEffect(() => {
    if (!outdated || saving) return;
    setEditing(undefined);
    notify(account.managed ? "The server manages this Boat key now." : connectionChanged, true);
  }, [outdated, saving]);

  function close() {
    flushSync(() => setEditing(undefined));
    change.current?.focus({ preventScroll: true });
  }

  async function save(key: string) {
    if (!editing || outdated || saving) return;
    setSaving(true);
    try {
      const next = await saveBoatKey(key, editing);
      live.edit(boatAccount, () => next);
      close();
      notify("Boat API key updated");
    } catch (error) {
      const code = error instanceof CallError && error.code;
      let conflict = "Use a key from the connected Boat account.";
      // Core also says "conflict" if the connection has changed, and "denied" if the server took over the key.
      if (code === "conflict" || code === "denied") {
        const now = await check();
        if (!now || now.managed || now.revision !== editing.revision) {
          close();
          if (code === "conflict") conflict = connectionChanged;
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
          disabled={!!editing}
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
              <Button ref={change} disabled={busy} onClick={() => setEditing(account)}>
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
