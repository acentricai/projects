import { useEffect, useState } from "react";
import { Button, Input, useToast, Welcome, WelcomeForm } from "../ui/index.ts";
import { providers } from "../ui/providers.ts";
import { cancelLogin, startLogin, submitCode, type Login } from "./logins.ts";
import "./sign-in.css";

const failures: Record<string, string> = {
  expired: "Sign-in expired",
  declined: "Access declined",
  wrong_github: "Sign in with the original GitHub account",
};

/** One sign-in, from the first step to its failure. Mount it anew for every login. */
export function SignIn({
  login,
  busy,
  run,
}: {
  login: Login;
  busy: boolean;
  /** Runs an action, reports its failure and reads the login again. */
  run: (action: () => Promise<void>) => void;
}) {
  const [code, setCode] = useState("");
  const [opened, setOpened] = useState(false);
  const notify = useToast();
  const { name, site } = login.provider === "github" ? { name: "GitHub", site: "GitHub" } : providers[login.provider];
  const waiting = login.status === "starting" || login.status === "checking";
  const failed = login.status === "failed";
  const invalid = login.problem === "invalid_code";
  const takesCode = "flow" in login && login.flow === "code";
  const pasted = takesCode && !!code.trim();

  useEffect(() => {
    if (!invalid) return;
    setCode("");
    notify("That code didn’t work. Paste the full code and try again.", true);
  }, [invalid]);

  function submit() {
    if (waiting || busy) return;
    if (failed) return run(() => startLogin(login.provider, login.account));
    if (pasted) return run(() => submitCode(login.id, code.trim()));
    if (!login.url) return;
    if (login.user_code)
      void navigator.clipboard
        ?.writeText(login.user_code)
        .catch(() => notify("Select and copy the code shown here.", true));
    window.open(login.url, "_blank", "noopener,noreferrer");
    setOpened(true);
  }

  return (
    <Welcome
      title={failed ? (failures[login.problem ?? ""] ?? "Couldn’t connect to " + name) : "Connect " + name}
      state={waiting || (opened && login.user_code && !failed) ? "busy" : undefined}
    >
      <WelcomeForm
        onSubmit={(e) => {
          e.preventDefault();
          submit();
        }}
      >
        {!failed && login.user_code && <output className="shown-code">{login.user_code}</output>}
        {!failed && takesCode && login.status !== "starting" && (
          <Input
            autoFocus
            aria-label={"Code from " + site}
            aria-invalid={invalid && !code}
            placeholder="Paste the code"
            value={code}
            autoComplete="one-time-code"
            spellCheck={false}
            readOnly={waiting || busy}
            onChange={(e) => {
              setCode(e.target.value);
              notify(null);
            }}
          />
        )}
        <Button type="submit" kind="primary" busy={busy || waiting}>
          {failed
            ? "Try again"
            : waiting
              ? "Connecting"
              : login.user_code
                ? "Copy code and open " + site
                : pasted
                  ? "Connect"
                  : "Open " + site}
        </Button>
        <Button kind="ghost" disabled={busy} onClick={() => run(() => cancelLogin(login))}>
          Cancel
        </Button>
      </WelcomeForm>
    </Welcome>
  );
}
