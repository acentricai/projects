import { ArrowUpRight, Plus, RefreshCw } from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { call } from "../api/client.ts";
import { useLive, useLiveStore } from "../api/useLive.ts";
import { Button, GitHubPicture, SettingRow, useToast } from "../ui/index.ts";
import { gitHubSettings, startLogin } from "./logins.ts";
import { SignIn } from "./SignIn.tsx";
import { useAction } from "./use-action.ts";
import { useLoginNews } from "./use-login-news.ts";

/** The GitHub accounts that commands use, the first connected one before the others. */
export function GitHub() {
  const live = useLiveStore();
  const notify = useToast();
  const { value, error } = useLive(gitHubSettings);
  const { busy, run } = useAction(gitHubSettings);
  const [checking, setChecking] = useState(false);
  const [confirming, setConfirming] = useState<string>();
  const login = value?.login;
  const accounts = useMemo(() => value?.accounts ?? [], [value]);
  const connected = accounts.filter((a) => a.connected);
  const disabled = busy || checking || !!login;
  useLoginNews(login, accounts, "GitHub account");

  /** Core asks GitHub about every account. The saved list stays on screen meanwhile. */
  async function check() {
    setConfirming(undefined);
    setChecking(true);
    try {
      const now = await call("POST /v1/github/check", {});
      live.edit(gitHubSettings, () => now);
    } catch {
      notify("Couldn’t refresh GitHub accounts.", true);
    }
    setChecking(false);
  }
  useEffect(() => void check(), []);

  function connect(account?: string) {
    setConfirming(undefined);
    void run(() => startLogin("github", account), { conflict: "A sign-in is already in progress." });
  }
  async function disconnect(account: string, next: string) {
    setConfirming(undefined);
    const done = await run(() => call("DELETE /v1/github/{account}", { params: { account }, query: { next } }), {
      conflict: "GitHub access changed. Review the accounts and try again.",
    });
    if (done) notify("GitHub account disconnected");
  }

  return (
    <section aria-labelledby="github-heading">
      <div className="flex between">
        <h2 id="github-heading">GitHub accounts</h2>
        <div className="flex">
          <Button
            kind="ghost"
            size="icon"
            aria-label="Refresh GitHub accounts"
            busy={checking}
            disabled={busy || !!login}
            onClick={() => void check()}
          >
            {!checking && <RefreshCw />}
          </Button>
          {!login && (
            <Button disabled={!value || disabled} onClick={() => connect()}>
              <Plus aria-hidden="true" />
              Add account
            </Button>
          )}
        </div>
      </div>
      {login && (
        <SignIn
          key={login.id}
          card
          login={{ ...login, provider: "github" }}
          again={accounts.find(({ id }) => id === login.account)?.name}
          busy={busy}
          run={run}
        />
      )}
      {!value && (
        <span role="status" className="muted">
          {error ? "Couldn’t load accounts." : "Loading accounts…"}
        </span>
      )}
      {value && (
        <>
          {accounts.length > 0 && (
            <div className="settings-card">
              {accounts.map((account) => {
                const active = account.id === connected[0]?.id;
                // Commands need one, so the last one can only be connected again.
                const next = connected.find(({ id }) => id !== account.id);
                const asking = confirming === account.id && next;
                return (
                  <div className="settings-row github-row" key={account.id}>
                    <div className="flex grow">
                      <GitHubPicture picture={account.picture} />
                      <div className="setting-label grow">
                        <span>{account.name}</span>
                        <p>
                          {asking
                            ? active
                              ? "New commands will use @" + next.name + "."
                              : "Remove this connection from Projects?"
                            : !account.connected
                              ? "Reconnect to restore repository access"
                              : active
                                ? "Used for new commands in all projects"
                                : "Connected"}
                        </p>
                      </div>
                    </div>
                    <div className="flex">
                      {asking ? (
                        <>
                          <Button kind="ghost" onClick={() => setConfirming(undefined)}>
                            Cancel
                          </Button>
                          <Button className="red" disabled={disabled} onClick={() => void disconnect(account.id, next.id)}>
                            Disconnect
                          </Button>
                        </>
                      ) : (
                        <>
                          {(!account.connected || !next) && (
                            <Button
                              aria-label={"Reconnect " + account.name}
                              disabled={disabled}
                              onClick={() => connect(account.id)}
                            >
                              Reconnect
                            </Button>
                          )}
                          {next && (
                            <Button
                              kind="ghost"
                              aria-label={"Disconnect " + account.name}
                              disabled={disabled}
                              onClick={() => setConfirming(account.id)}
                            >
                              Disconnect
                            </Button>
                          )}
                        </>
                      )}
                    </div>
                  </div>
                );
              })}
            </div>
          )}
          <div className="settings-card github-access">
            <SettingRow name="Organization access">
              <Button onClick={() => window.open(value.access_url, "_blank", "noopener,noreferrer")}>
                Open GitHub <ArrowUpRight aria-hidden="true" />
              </Button>
            </SettingRow>
          </div>
        </>
      )}
    </section>
  );
}
