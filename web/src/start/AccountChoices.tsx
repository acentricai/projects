import { ChevronRight } from "lucide-react";
import { Button, ProviderMark } from "../ui/index.ts";
import "../ui/account-card.css";
import { accountLabel } from "../ui/providers.ts";
import type { ModelAccess } from "./useModelAccess.ts";

/** The accounts that a new project may use, with the number of allowed models. */
export function AccountChoices({ access, edit }: { access: ModelAccess; edit: (account: string) => void }) {
  const { accounts, manager, loading, failed, refresh } = access;
  return (
    <div className="setup-fields">
      {accounts.length > 0 && (
        <div className="settings-card setup-accounts">
          {accounts.map((a) => {
            const count = a.models?.length ?? 0;
            const identity = a.email || a.id;
            return (
              <div key={a.id} className="setup-account flex">
                <button
                  type="button"
                  className="flex grow"
                  aria-label={accountLabel(a) + ", " + identity}
                  disabled={a.loading || a.failed || !count}
                  onClick={() => edit(a.id)}
                >
                  <ProviderMark provider={a.provider} />
                  <span className="account-label grow">
                    <span>{accountLabel(a)}</span>
                    <span className="account-identity">{identity}</span>
                  </span>
                  <span className="account-count">
                    {a.loading
                      ? "Loading…"
                      : a.failed
                        ? "Unavailable"
                        : `${Object.keys(a.grants).length} of ${count} ${count === 1 ? "model" : "models"}`}
                  </span>
                  {count > 0 && !a.failed && <ChevronRight className="muted" aria-hidden="true" />}
                </button>
                {a.failed && (
                  <Button disabled={loading} onClick={refresh}>
                    Retry
                  </Button>
                )}
              </div>
            );
          })}
        </div>
      )}
      {!accounts.length && loading && (
        <div className="secondary" role="status">
          Loading accounts…
        </div>
      )}
      {(failed || (!loading && !accounts.length)) && (
        <div className="settings-card settings-row between" role="status">
          <span>{failed ? "Couldn’t load accounts." : "Connect an account in Account Settings."}</span>
          <Button onClick={refresh}>Retry</Button>
        </div>
      )}
      {!failed && !loading && accounts.length > 0 && !manager.account && (
        <div className="secondary" role="status">
          Allow at least one model to continue.
        </div>
      )}
    </div>
  );
}
