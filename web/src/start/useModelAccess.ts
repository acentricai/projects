import { useEffect, useState } from "react";
import { call } from "../api/client.ts";
import type { ModelGrants } from "../project/ModelRow.tsx";
import { chooseManager, withModels, type DraftAccount, type Wish } from "./choice.ts";

/**
 * The accounts and models that a new project may use. They are read when the
 * screen opens and on refresh, not with every change: each list of models can
 * cost a request to its provider, and must not move while someone edits it.
 */
export function useModelAccess() {
  const [accounts, setAccounts] = useState<DraftAccount[]>();
  const [failed, setFailed] = useState(false);
  const [round, setRound] = useState(0);
  const [wish, choose] = useState<Wish>();

  function change(id: string, next: (account: DraftAccount) => DraftAccount) {
    setAccounts((all) => all?.map((a) => (a.id === id ? next(a) : a)));
  }

  useEffect(() => {
    const stopped = new AbortController();
    const { signal } = stopped;
    async function models(account: string) {
      try {
        const list = await call("GET /v1/accounts/{account}/models", { params: { account }, signal });
        if (!signal.aborted) change(account, (a) => withModels(a, list));
      } catch {
        if (!signal.aborted) change(account, (a) => ({ ...a, loading: false, failed: true }));
      }
    }
    async function load() {
      try {
        const { accounts: list } = await call("GET /v1/accounts", { signal });
        if (signal.aborted) return;
        setAccounts((old) =>
          list.map((a) => {
            const { models, grants = {}, earlier = {} } = old?.find(({ id }) => id === a.id) ?? {};
            return { ...a, models, grants, earlier, loading: true, failed: false };
          }),
        );
        for (const { id } of list) void models(id);
      } catch {
        if (!signal.aborted) setFailed(true);
      }
    }
    void load();
    return () => stopped.abort();
  }, [round]);

  return {
    accounts: accounts ?? [],
    loading: !failed && (!accounts || accounts.some((a) => a.loading)),
    failed,
    manager: chooseManager(accounts ?? [], wish),
    choose,
    edit(id: string, next: (grants: ModelGrants) => ModelGrants) {
      change(id, (a) => ({ ...a, earlier: { ...a.earlier, ...a.grants }, grants: next(a.grants) }));
    },
    refresh() {
      setFailed(false);
      setAccounts((all) => all?.map((a) => ({ ...a, loading: true })));
      setRound((n) => n + 1);
    },
  };
}
export type ModelAccess = ReturnType<typeof useModelAccess>;
