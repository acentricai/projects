import { useRef, useState } from "react";
import { call, CallError, explain } from "../api/client.ts";
import type { AccountGrants, AccountSettings, Choice, ProjectGrants } from "../api/generated.ts";
import type { Query } from "../api/live.ts";
import { useLive, useLiveStore } from "../api/useLive.ts";
import { useToast } from "../ui/index.ts";

const accounts: Query<AccountSettings> = {
  key: "accounts",
  load: (signal) => call("GET /v1/accounts", { signal }),
  changedBy: ({ kind }) => kind === "account",
};

type Change = (before: AccountGrants) => AccountGrants;
type Write = { account: string; change: Change };

function preview(view: ProjectGrants, { account, change }: Write): ProjectGrants {
  const before = view.grants[account] ?? {};
  return {
    ...view,
    grants: { ...view.grants, [account]: change(before) },
    inactive: { ...view.inactive, [account]: { ...view.inactive[account], ...before } },
  };
}

// Keep the last acknowledged rules separate from previews. A rejected or
// cancelled edit leaves later edits in the queue, applied to those rules.
export function useAccountSettings(project: string) {
  const notify = useToast();
  const live = useLiveStore();
  const query: Query<ProjectGrants> = {
    key: `projects/${project}/grants`,
    load: (signal) => call("GET /v1/projects/{project}/grants", { params: { project }, signal }),
    changedBy: ({ kind }) => kind === "project" || kind === "account",
  };
  const profiles = useLive(accounts);
  const { value, error } = useLive(query);
  const saved = useRef(value);
  const queue = useRef<Write[]>([]);
  const [optimistic, setOptimistic] = useState<ProjectGrants>();
  const [pending, setPending] = useState<Choice>();
  const [confirming, setConfirming] = useState(false);
  const [round, setRound] = useState(0);

  function refresh() {
    if (queue.current.length) return;
    live.refresh(query);
    live.refresh(accounts);
    setRound((n) => n + 1);
  }

  function save(account: string, change: Change) {
    if (!value) return;
    if (!queue.current.length) saved.current = value;
    queue.current.push({ account, change });
    setOptimistic(queue.current.reduce(preview, saved.current!));
    if (queue.current.length === 1) void submit();
  }

  function advance() {
    setPending(undefined);
    queue.current.shift();
    if (!queue.current.length) return setOptimistic(undefined);
    setOptimistic(queue.current.reduce(preview, saved.current!));
    void submit();
  }

  async function submit(confirmed?: Choice) {
    const { account, change } = queue.current[0];
    const before = saved.current!.grants[account] ?? {};
    const grants = change(before);
    if (before === grants) return advance();
    setConfirming(!!confirmed);
    try {
      const next = await call("PUT /v1/projects/{project}/accounts/{account}", {
        params: { project, account }, body: { before, grants, confirmed },
      });
      saved.current = next;
      live.edit(query, () => next);
      const delta = Object.keys(grants).length - Object.keys(before).length;
      notify(delta ? (delta > 0 ? "Model allowed" : "Model disabled") : "Model capabilities updated");
    } catch (e) {
      if (e instanceof CallError && e.code === "conflict") {
        const current = e.current as ProjectGrants | undefined;
        if (current?.confirm) {
          setPending(current.manager);
          return;
        }
        // Someone else changed this catalog. Never replay a queue against
        // different models, even if some of their IDs still match.
        queue.current = [];
        refresh();
      }
      notify(explain(e, {
        conflict: "Model access changed elsewhere. Reloading…",
        unavailable: "Couldn’t save model access. Try again.",
      }), true);
    } finally {
      setConfirming(false);
    }
    advance();
  }

  const failure = profiles.error ?? error;
  return {
    list: profiles.value?.accounts, access: optimistic ?? value,
    problem: failure && explain(failure), round, refresh, save,
    saving: !!optimistic, pending: !!pending, confirming,
    confirm: () => submit(pending), cancel: advance,
  };
}
