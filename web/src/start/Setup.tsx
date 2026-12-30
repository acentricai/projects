import { Check, Plus } from "lucide-react";
import { useEffect, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { saveBoatKey } from "../account/boat.ts";
import { BoatKeyForm } from "../account/BoatKeyForm.tsx";
import { accountSettings, gitHubSettings, startLogin, type Login, type Source } from "../account/logins.ts";
import { SignIn } from "../account/SignIn.tsx";
import { call, CallError, explain } from "../api/client.ts";
import type { Query } from "../api/live.ts";
import { useLive, useLiveStore } from "../api/useLive.ts";
import { replaceRoute } from "../app/route.ts";
import { BoatMark, Button, GitHubPicture, Input, ProviderMark, useToast, Welcome, WelcomeForm } from "../ui/index.ts";
import { providers, type ProviderId } from "../ui/providers.ts";
import { nextStep, readPassed, setupFacts, writePassed, type Passed } from "./steps.ts";
import "./setup.css";

/**
 * Shows the steps of setup until it is done, and then the product. A new
 * installation continues with "Create project". Core creates nothing by itself.
 */
export function Setup({ children }: { children: ReactNode }) {
  // Stays subscribed after setup, because "Create project" chooses its key by it.
  const { value: facts, error } = useLive(setupFacts);
  const [passed, setPassed] = useState(readPassed);
  const [entered, setEntered] = useState(false);
  const step = facts && nextStep(facts, passed);

  // Before anything is painted. A later problem, such as a lost connection to
  // GitHub, does not take the product away from someone who uses it.
  useLayoutEffect(() => {
    if (step !== "done" || entered) return;
    if (!facts?.first_project) replaceRoute({ at: "new-project" });
    setEntered(true);
  }, [step, entered]);

  function pass(what: Passed) {
    const next = [...passed, what];
    writePassed(next);
    setPassed(next);
  }

  if (entered) return children;
  switch (step) {
    case undefined:
      return error ? <Welcome title="Can’t reach your core" state="offline" /> : null;
    case "accounts":
      return <Accounts pass={() => pass("accounts")} />;
    case "boat":
      return <Boat />;
    case "github":
      return <GitHub pass={() => pass("github")} />;
    case "owner":
      return <Name />;
    case "done":
      return null;
  }
}

/** Runs one action at a time, tells why it failed, and then shows what Core has now. */
function useAction(shown?: Query<{ login?: Login | object }>) {
  const live = useLiveStore();
  const notify = useToast();
  const [busy, setBusy] = useState(false);

  async function run(action: () => Promise<unknown>) {
    if (busy) return;
    notify(null);
    setBusy(true);
    try {
      await action();
    } catch (error) {
      notify(explain(error), true);
    }
    // Buttons wait for the answer, so that nobody starts the same thing twice.
    const read = async (query: Query<unknown>) => {
      const value = await query.load(AbortSignal.timeout(10_000));
      live.edit(query, () => value);
    };
    await Promise.allSettled([read(setupFacts), shown && read(shown)]);
    setBusy(false);
  }
  return { busy, run: (action: () => Promise<unknown>) => void run(action) };
}

function Accounts({ pass }: { pass: () => void }) {
  const { value } = useLive(accountSettings);
  const { busy, run } = useAction(accountSettings);
  const [starting, setStarting] = useState<ProviderId>();
  if (!value) return null;
  if (value.login) return <SignIn key={value.login.id} login={value.login} busy={busy} run={run} />;
  const connected = value.accounts.filter(({ state }) => state === "connected" || state === "unverified");

  function connect(provider: ProviderId) {
    setStarting(provider);
    run(() => startLogin(provider));
  }
  return (
    <Welcome title="Connect your accounts">
      <WelcomeForm
        onSubmit={(e) => {
          e.preventDefault();
          if (connected.length) pass();
        }}
      >
        <ul className="account-list">
          {(Object.keys(providers) as ProviderId[]).map((id) => {
            const { name } = providers[id];
            const names = connected.filter((a) => a.provider === id).map((a) => a.name);
            return (
              <li key={id}>
                <ProviderMark provider={id} />
                <span className="account-name">
                  {name}
                  {names.length > 0 && (
                    <small title={names.join(", ")}>{names.length === 1 ? names[0] : names.length + " accounts"}</small>
                  )}
                </span>
                {names.length > 0 ? (
                  <>
                    <Connected />
                    <Button
                      kind="ghost"
                      size="icon"
                      aria-label={"Add another " + name + " account"}
                      disabled={busy}
                      onClick={() => connect(id)}
                    >
                      <Plus />
                    </Button>
                  </>
                ) : (
                  <Button
                    aria-label={"Connect " + name}
                    busy={busy && starting === id}
                    disabled={busy}
                    onClick={() => connect(id)}
                  >
                    Connect
                  </Button>
                )}
              </li>
            );
          })}
        </ul>
        <Button type="submit" kind="primary" disabled={!connected.length || busy}>
          Continue
        </Button>
      </WelcomeForm>
    </Welcome>
  );
}

const Connected = () => <Check className="account-check" role="img" aria-label="Connected" />;

function Boat() {
  const { busy, run } = useAction();
  return (
    <Welcome title="Connect Boat" logo={<BoatMark size={44} />}>
      <BoatKeyForm busy={busy} save={(key) => run(() => saveBoatKey(key))} />
    </Welcome>
  );
}

function GitHub({ pass }: { pass: () => void }) {
  const { value } = useLive(gitHubSettings);
  const { busy, run } = useAction(gitHubSettings);
  const started = useRef(false);
  const login = value?.login;
  const accounts = value?.accounts ?? [];
  const connected = accounts.some((a) => a.connected);
  const start = (account?: string) => run(() => startLogin("github", account));

  // Asks for a code at once when nothing is connected yet, but only once.
  const automatic = !!value && !login && !accounts.length;
  useEffect(() => {
    if (!automatic || started.current) return;
    started.current = true;
    start();
  }, [automatic]);

  if (!value) return null;
  if (login) return <SignIn key={login.id} login={{ ...login, provider: "github" }} busy={busy} run={run} />;
  return (
    <Welcome title="Connect GitHub">
      <WelcomeForm
        onSubmit={(e) => {
          e.preventDefault();
          if (connected) pass();
          else start(accounts[0]?.id);
        }}
      >
        {accounts.length > 0 && (
          <ul className="account-list">
            {accounts.map((account) => (
              <li key={account.id}>
                <GitHubPicture picture={account.picture} />
                <span className="account-name">{account.name}</span>
                {account.connected ? (
                  <Connected />
                ) : (
                  <Button aria-label={"Reconnect " + account.name} disabled={busy} onClick={() => start(account.id)}>
                    Reconnect
                  </Button>
                )}
              </li>
            ))}
          </ul>
        )}
        <Button type="submit" kind="primary" busy={busy}>
          {connected ? "Continue" : accounts.length ? "Reconnect GitHub" : "Connect GitHub"}
        </Button>
        {accounts.length > 0 && (
          <Button kind="ghost" disabled={busy} onClick={() => start()}>
            Add another account
          </Button>
        )}
      </WelcomeForm>
    </Welcome>
  );
}

function Name() {
  const { busy, run } = useAction();
  const [name, setName] = useState("");

  async function save() {
    const { revision, name: taken } = await call("GET /v1/owner", {});
    if (taken) return; // Another tab was faster, and its name stays.
    try {
      await call("PATCH /v1/owner", {
        body: { revision, name: name.trim(), timezone: Intl.DateTimeFormat().resolvedOptions().timeZone },
      });
    } catch (error) {
      if (!(error instanceof CallError && error.code === "conflict")) throw error;
    }
  }
  return (
    <Welcome title="What should we call you?">
      <WelcomeForm
        onSubmit={(e) => {
          e.preventDefault();
          run(save);
        }}
      >
        <Input
          autoFocus
          aria-label="Your name"
          placeholder="Your name"
          autoComplete="name"
          spellCheck={false}
          value={name}
          maxLength={100}
          readOnly={busy}
          onChange={(e) => setName(e.target.value)}
        />
        <Button type="submit" kind="primary" busy={busy} disabled={!name.trim()}>
          Let’s Build
        </Button>
      </WelcomeForm>
    </Welcome>
  );
}
