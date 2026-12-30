import * as Menu from "@radix-ui/react-dropdown-menu";
import { Plus, RefreshCw } from "lucide-react";
import { useMemo, useState } from "react";
import { useLive } from "../api/useLive.ts";
import { Button, ProviderMark } from "../ui/index.ts";
import { providers, type ProviderId } from "../ui/providers.ts";
import { accountSettings, startLogin } from "./logins.ts";
import { ProviderAccount } from "./ProviderAccount.tsx";
import { SignIn } from "./SignIn.tsx";
import { useAction } from "./use-action.ts";
import { useLoginNews } from "./use-login-news.ts";
import "./providers.css";

/** The accounts at Claude, ChatGPT and Antigravity that agents can use. */
export function ProviderAccounts() {
  const { value, error } = useLive(accountSettings);
  const { busy, run } = useAction(accountSettings);
  /** Goes up when someone asks to check every account again. */
  const [round, setRound] = useState(0);
  const login = value?.login;
  const known = useMemo(
    () => (value?.accounts ?? []).map(({ id, state }) => ({ id, connected: state !== "signed_out" })),
    [value],
  );
  useLoginNews(login, known, "Account");
  const connect = (provider: ProviderId, account?: string) =>
    void run(() => startLogin(provider, account), { conflict: "A sign-in is already in progress." });

  return (
    <section className="profile-accounts" aria-labelledby="providers-heading">
      <div className="flex between">
        <h2 id="providers-heading">Provider accounts</h2>
        <div className="flex">
          <Button
            size="icon"
            kind="ghost"
            aria-label="Refresh accounts"
            disabled={busy || !value}
            onClick={() => setRound((n) => n + 1)}
          >
            <RefreshCw />
          </Button>
          {!login && <AddAccount disabled={busy || !value} connect={connect} />}
        </div>
      </div>
      {login && <SignIn key={login.id} card login={login} busy={busy} run={run} />}
      {!value && (
        <span className="muted" role="status">
          {error ? "Couldn’t load accounts." : "Loading accounts…"}
        </span>
      )}
      {value && !value.accounts.length && !login && (
        <div className="settings-row settings-card muted">No provider accounts connected.</div>
      )}
      {value?.accounts.map((a) => (
        <ProviderAccount
          key={a.id}
          account={a}
          round={round}
          canConnect={!busy && !login}
          connect={() => connect(a.provider, a.id)}
        />
      ))}
    </section>
  );
}

function AddAccount({ disabled, connect }: { disabled: boolean; connect: (provider: ProviderId) => void }) {
  return (
    <Menu.Root>
      <Menu.Trigger asChild>
        <Button disabled={disabled}>
          <Plus aria-hidden="true" />
          Add account
        </Button>
      </Menu.Trigger>
      <Menu.Portal>
        <Menu.Content
          className="ade-popup sidebar-menu provider-menu"
          align="end"
          sideOffset={5}
          collisionPadding={12}
        >
          {(Object.keys(providers) as ProviderId[]).map((id) => (
            <Menu.Item className="sidebar-item" key={id} onSelect={() => connect(id)}>
              <ProviderMark provider={id} />
              {providers[id].name}
            </Menu.Item>
          ))}
        </Menu.Content>
      </Menu.Portal>
    </Menu.Root>
  );
}
