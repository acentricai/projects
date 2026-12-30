import { ChevronDown } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { call } from "../api/client.ts";
import type { Account } from "../api/generated.ts";
import { useLiveStore } from "../api/useLive.ts";
import { useEdits } from "../data/use-edits.ts";
import { Button, NameField, ProviderMark, SettingRow, useToast } from "../ui/index.ts";
import { accountLabel, planName, providers } from "../ui/providers.ts";
import { Compaction } from "./Compaction.tsx";
import { accountSettings, checkAccount, withAccount } from "./logins.ts";
import { useAction } from "./use-action.ts";
import "../ui/account-card.css";

type Props = {
  account: Account;
  /** Another number means: check again who is signed in. */
  round: number;
  canConnect: boolean;
  connect: () => void;
};

const refusals = {
  busy: "An agent is using this account. Try again later.",
  conflict: "Couldn’t sign out of this account. Try again.",
};
const removal = { ...refusals, conflict: "Sign out of this account before you remove it." };

/** One account. Open, it has a name, compaction, and the ways to sign out, connect again or remove it. */
export function ProviderAccount({ account: a, round, canConnect, connect }: Props) {
  const live = useLiveStore();
  const notify = useToast();
  const [open, setOpen] = useState(false);
  const [confirming, setConfirming] = useState(false);
  const [again, setAgain] = useState(0);
  const [checking, setChecking] = useState(false);
  const [unavailable, setUnavailable] = useState(false);
  const show = (next?: Account) => live.edit(accountSettings, withAccount(a.id, next));
  const { save, saving } = useEdits(a, show);
  const { busy, run } = useAction();
  const signedOut = a.state === "signed_out";
  const brand = providers[a.provider].name;
  const params = { account: a.id };

  // After a restart, Core knows who is signed in only when it has asked. A slow
  // provider delays only its own row.
  const asked = useRef(round);
  useEffect(() => {
    const wanted = asked.current !== round;
    asked.current = round;
    if (!wanted && a.state !== "unverified") return;
    let stale = false;
    setChecking(true);
    setUnavailable(false);
    checkAccount(a.id)
      .then((next) => !stale && show(next))
      .catch(() => !stale && setUnavailable(true))
      .finally(() => !stale && setChecking(false));
    return () => {
      stale = true;
      setChecking(false);
    };
  }, [a.id, a.state, again, round]);

  const status = checking
    ? "Checking…"
    : unavailable
      ? "Unavailable"
      : {
          connected: a.plan ? planName(a.plan) : "Connected",
          signed_out: "Signed out",
          identity_mismatch: "Check identity",
          unverified: "Unverified",
        }[a.state];

  async function signOut() {
    const done = await run(async () => show(await call("POST /v1/accounts/{account}/sign-out", { params })), refusals);
    if (!done) return;
    setConfirming(false);
    notify("Account signed out");
  }
  async function remove() {
    const done = await run(async () => {
      await call("DELETE /v1/accounts/{account}", { params });
      show();
    }, removal);
    if (done) notify("Account removed");
  }

  return (
    <div className="settings-card account-card">
      <button
        type="button"
        className="account-header flex"
        aria-expanded={open}
        onClick={() => {
          setOpen(!open);
          setConfirming(false);
        }}
      >
        <ProviderMark provider={a.provider} />
        <span className="account-label grow">
          <span>{accountLabel(a)}</span>
          <span className="account-identity">
            {[a.email, a.workspace].filter(Boolean).join(" · ") || (checking ? providers[a.provider].site : a.id)}
          </span>
        </span>
        <span className="account-count">{status}</span>
        <ChevronDown className="account-chevron" aria-hidden="true" />
      </button>
      {open && (
        <>
          <SettingRow name="Account name" htmlFor={"name-" + a.id}>
            <NameField
              id={"name-" + a.id}
              name={a.name}
              missing="Enter an account name."
              onSave={(name) =>
                save("Account name updated", ({ revision }) =>
                  call("PATCH /v1/accounts/{account}", { params, body: { revision, name } }),
                )
              }
            />
          </SettingRow>
          {a.provider !== "antigravity" && (
            <Compaction
              account={a}
              save={(tokens) =>
                save("Automatic compaction updated", ({ revision }) =>
                  call("PUT /v1/accounts/{account}/compaction", { params, body: { revision, tokens } }),
                )
              }
            />
          )}
          {a.state === "unverified" ? (
            <SettingRow name="Connection">
              <Button disabled={checking} onClick={() => setAgain((n) => n + 1)}>
                Check again
              </Button>
            </SettingRow>
          ) : confirming ? (
            <div className="settings-row profile-actions">
              <div className="setting-label grow">
                <span>{signedOut ? "Remove this profile?" : "Sign out of " + brand + "?"}</span>
                <p>
                  {signedOut
                    ? "This permanently deletes the profile and its saved sessions."
                    : a.provider === "antigravity"
                      ? "Agents will lose access. If this profile has saved sessions, you may need to add a new account."
                      : "Agents using this account will need you to reconnect it. Project access stays unchanged."}
                </p>
              </div>
              <div className="flex">
                <Button kind="ghost" disabled={busy} onClick={() => setConfirming(false)}>
                  Cancel
                </Button>
                <Button className="red" busy={busy} disabled={saving} onClick={() => void (signedOut ? remove() : signOut())}>
                  {signedOut ? "Remove account" : "Sign out"}
                </Button>
              </div>
            </div>
          ) : (
            <div className="settings-row profile-actions">
              <span className="grow">Connection</span>
              <div className="flex">
                {signedOut && (
                  <Button disabled={!canConnect || saving} onClick={connect}>
                    Reconnect
                  </Button>
                )}
                <Button disabled={saving} onClick={() => setConfirming(true)}>
                  {signedOut ? "Remove account" : "Sign out"}
                </Button>
              </div>
            </div>
          )}
        </>
      )}
    </div>
  );
}
