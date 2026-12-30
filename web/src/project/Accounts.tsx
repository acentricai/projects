import { useEffect, useState } from "react";
import * as Dialog from "@radix-ui/react-dialog";
import { ChevronDown, RefreshCw } from "lucide-react";
import { call } from "../api/client.ts";
import type { Account, Model, Project, ProjectGrants } from "../api/generated.ts";
import { Button, ProviderMark } from "../ui/index.ts";
import { accountLabel, providers } from "../ui/providers.ts";
import { ModelRow } from "./ModelRow.tsx";
import { useAccountSettings } from "./useAccountSettings.ts";
import "../ui/account-card.css";
import "./accounts.css";

export function Accounts({ project }: { project: Project }) {
  const {
    list, access, problem, save, refresh, round, saving, pending, confirming, confirm, cancel,
  } = useAccountSettings(project.id);

  return (
    <div className="settings-page model-page" aria-busy={saving}>
      <h1>Accounts &amp; Models</h1>
      <section aria-labelledby="accounts-heading">
        <div className="flex between">
          <h2 id="accounts-heading">Connected accounts</h2>
          <Button
            size="icon"
            kind="ghost"
            aria-label="Refresh accounts and models"
            title="Refresh accounts and models"
            onClick={refresh}
            disabled={saving || (!list && !problem)}
          >
            <RefreshCw />
          </Button>
        </div>
        {problem && (
          <div className="settings-card settings-row between" role="alert">
            {problem}<Button disabled={saving} onClick={refresh}>Retry</Button>
          </div>
        )}
        {access && list?.map((account, index) => (
          <AccountCard
            key={account.id}
            account={account}
            access={access}
            round={round}
            expanded={index === 0}
            save={save}
            retry={refresh}
          />
        ))}
        {!problem && (!access || !list?.length) && (
          <div className="settings-card settings-row secondary" role="status">
            {list && access ? "No connected accounts." : "Loading accounts…"}
          </div>
        )}
      </section>
      <Dialog.Root
        open={pending}
        onOpenChange={(next) => {
          if (!next && !confirming) cancel();
        }}
      >
        <Dialog.Portal>
          <Dialog.Overlay className="ade-scrim">
            <Dialog.Content className="ade-dialog delete-dialog">
              <Dialog.Title>Change model access?</Dialog.Title>
              <Dialog.Description>
                The Manager’s current selection will need to be checked
                again. Affected agents in <strong>{project.name}</strong> may
                stop until they have access. Their assignments won’t change
                automatically.
              </Dialog.Description>
              <footer className="flex">
                <Dialog.Close asChild>
                  <Button disabled={confirming}>Cancel</Button>
                </Dialog.Close>
                <Button kind="primary" busy={confirming} onClick={confirm}>
                  Change access
                </Button>
              </footer>
            </Dialog.Content>
          </Dialog.Overlay>
        </Dialog.Portal>
      </Dialog.Root>
    </div>
  );
}

type CardProps = {
  account: Account;
  access: ProjectGrants;
  expanded: boolean;
  round: number;
  retry: () => void;
  save: ReturnType<typeof useAccountSettings>["save"];
};

function AccountCard({ account, access, expanded, round, retry, save }: CardProps) {
  const [open, setOpen] = useState(expanded);
  const [catalog, setCatalog] = useState<Model[] | null>();
  // The catalog can cost a request to the provider. Like Create project,
  // read once when opened and on explicit refresh, not on every grant.
  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    setCatalog(undefined);
    call("GET /v1/accounts/{account}/models", { params: { account: account.id }, signal })
      .then((models) => { if (!signal.aborted) setCatalog(models); })
      .catch(() => { if (!signal.aborted) setCatalog(null); });
    return () => controller.abort();
  }, [account.id, account.state, round]);

  const loading = catalog === undefined;
  const problem = catalog === null;
  const models = catalog ?? [];
  const grants = access.grants[account.id] ?? {};
  const known = new Set(models.map((m) => m.id));
  const missing = Object.keys(grants).filter((id) => !known.has(id));
  const allowed = Object.keys(grants).length - missing.length;
  const label = accountLabel(account);
  const identity =
    account.email || (loading ? providers[account.provider].site : account.id);
  const summary = loading
    ? "Loading models…"
    : problem
      ? "Couldn’t load models"
      : models.length
        ? `${allowed} of ${models.length} ${models.length === 1 ? "model" : "models"}`
        : "No models available";

  return (
    <div className="settings-card account-card">
      <button
        type="button"
        className="account-header flex"
        aria-expanded={open}
        aria-label={label + ", " + identity}
        onClick={() => setOpen(!open)}
      >
        <ProviderMark provider={account.provider} />
        <span className="account-label grow">
          <span>{label}</span>
          <span className="account-identity">{identity}</span>
        </span>
        <span className="account-count">{summary}</span>
        <ChevronDown aria-hidden="true" className="account-chevron" />
      </button>
      {open && !loading && (
        <>
          {problem && (
            <div className="account-retry">
              <Button size="small" onClick={retry}>
                Retry
              </Button>
            </div>
          )}
          {models.concat(missing.map((id) => ({
            id, name: id, reasoning: [], persistent: false, is_default: false, requires_reasoning: false,
          }))).map((model) => (
            <ModelRow
              key={model.id}
              missing={!known.has(model.id)}
              model={model}
              account={account.id}
              grants={grants}
              earlier={access.inactive[account.id]}
              save={(change) => save(account.id, change)}
            />
          ))}
        </>
      )}
    </div>
  );
}
