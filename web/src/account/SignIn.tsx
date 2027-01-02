import { useEffect, useRef, useState } from "react";
import { Button, GitHubMark, Input, ProviderMark, useToast, Welcome, WelcomeForm } from "../ui/index.ts";
import { providers } from "../ui/providers.ts";
import { cancelLogin, startLogin, submitCode, type Login } from "./logins.ts";
import type { Run } from "./use-action.ts";
import "./sign-in.css";

type Props = {
  login: Login;
  busy: boolean;
  /** Reports a failure and reads the login again. */
  run: Run;
  /** A card in the settings instead of a page. */
  card?: boolean;
  /** The name of the GitHub account that is being connected again. */
  again?: string;
};

/** One sign-in, from the first step to its failure. Mount it anew for every login. */
export function SignIn({ login, busy, run, card = false, again }: Props) {
  const [code, setCode] = useState("");
  const [opened, setOpened] = useState(false);
  const notify = useToast();
  const place = useRef<HTMLDivElement>(null);
  const { name, site } = login.provider === "github" ? { name: "GitHub", site: "GitHub" } : providers[login.provider];
  const download = login.provider !== "github" && login.status === "starting" && login.download_size
    ? { size: login.download_size, done: login.downloaded ?? 0 }
    : null;
  const waiting = login.status === "starting" || login.status === "checking";
  const failed = login.status === "failed";
  const invalid = login.problem === "invalid_code";
  const takesCode = "flow" in login && login.flow === "code";
  const pasted = takesCode && !!code.trim();

  useEffect(() => {
    place.current?.scrollIntoView({ block: "nearest" });
  }, [login.status]);
  useEffect(() => {
    if (!invalid) return;
    setCode("");
    notify("That code didn’t work. Paste the full code and try again.", true);
  }, [invalid]);

  function submit() {
    if (waiting || busy) return;
    if (failed) return void run(() => startLogin(login.provider, login.account));
    if (pasted) return void run(() => submitCode(login.id, code.trim()));
    if (!login.url) return;
    if (login.user_code)
      void navigator.clipboard
        ?.writeText(login.user_code)
        .catch(() => notify("Select and copy the code shown here.", true));
    window.open(login.url, "_blank", "noopener,noreferrer");
    setOpened(true);
  }

  async function cancel() {
    await run(() => cancelLogin(login));
  }

  const guidance: Record<string, string> = {
    download_offline: "Check your internet connection and try again.",
    download_space: "There isn’t enough space on this computer.",
    download_failed: "Wait a moment and try again.",
  };
  const advice = failed && guidance[login.problem ?? ""];
  const failures: Record<string, string> = {
    expired: "Sign-in expired",
    declined: "Access declined",
    wrong_github: "Sign in with " + (again ? "@" + again : "the original GitHub account"),
  };
  let title = again ? "Reconnect @" + again : "Connect " + name;
  if (download) title = (download.done === download.size ? "Installing " : "Downloading ") + name;
  if (failed) title = failures[login.problem ?? ""] ?? "Couldn’t connect to " + name;
  if (advice) title = "Couldn’t download " + name;
  const Form = card ? "form" : WelcomeForm;
  const form = (
    <Form
      className={card ? "sign-in-fields" : undefined}
      onSubmit={(e) => {
        e.preventDefault();
        submit();
      }}
    >
      {advice && <span className="sign-in-advice">{advice}</span>}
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
      {download ? (
        <Download name={name} {...download} />
      ) : (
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
      )}
      <Button kind="ghost" disabled={busy} onClick={() => void cancel()}>
        Cancel
      </Button>
    </Form>
  );
  if (card)
    return (
      <div ref={place} className="settings-card sign-in-card">
        <div className="flex">
          {login.provider === "github" ? <GitHubMark /> : <ProviderMark provider={login.provider} />}
          <span>{title}</span>
        </div>
        {form}
      </div>
    );
  return (
    <Welcome title={title} state={waiting || (opened && login.user_code && !failed) ? "busy" : undefined}>
      {form}
    </Welcome>
  );
}

function Download({ name, done, size }: { name: string; done: number; size: number }) {
  return (
    <div className="sign-in-download">
      <span>{Math.round(done / 1e6)} of {Math.round(size / 1e6)} MB</span>
      <span>{Math.floor((100 * done) / size)}%</span>
      <progress aria-label={name + " download"} value={done} max={size} />
      <span className="sign-in-advice">The download continues if you leave this page.</span>
    </div>
  );
}
