import { call } from "../api/client.ts";
import type { Account, Choice, Model } from "../api/generated.ts";
import type { Query } from "../api/live.ts";
import { useLive, useLiveAll, useLiveStore } from "../api/useLive.ts";
import { modelName } from "../ui/providers.ts";

const changedBy = ({ kind }: { kind: string }) => kind === "account" || kind === "project";

const accountList = (project: string): Query<Account[]> => ({
  key: "project-accounts/" + project,
  load: (signal) => call("GET /v1/projects/{project}/accounts", { params: { project }, signal }),
  changedBy,
});

const modelList = (project: string, account: string): Query<Model[]> => ({
  key: `project-models/${project}/${account}`,
  load: (signal) => call("GET /v1/projects/{project}/accounts/{account}/models", { params: { project, account }, signal }),
  changedBy,
});

/** Some providers name the settings of a model only when asked for that one. */
export const needsControls = ({ model }: Entry) => model.reasoning === null || model.persistent === null;

export const readControls = (project: string, { account, model }: Entry) =>
  call("GET /v1/projects/{project}/accounts/{account}/models/{model}", { params: { project, account: account.id, model: model.id } });

/** One row of the picker. */
export type Entry = { key: string; account: Account; model: Model; name: string };

/** The models that the project may use. Each account appears as soon as it is known. */
export function useModels(project: string) {
  const live = useLiveStore();
  const { value: all, error } = useLive(accountList(project));
  const accounts = (all ?? []).filter(({ state }) => state === "connected" || state === "unverified");
  const queries = accounts.map((account) => modelList(project, account.id));
  const lists = useLiveAll(queries);
  const entries = accounts.flatMap((account, i) =>
    (lists[i]?.value ?? []).map(
      (model): Entry => ({ key: JSON.stringify([account.id, model.id]), account, model, name: modelName(model) }),
    ),
  );
  return {
    /** Also those that nobody is signed in to. */
    accounts: all ?? [],
    entries,
    /** Whether a message may go out with this choice. Without the list of its account it may, because Core checks it. */
    usable(choice: Choice) {
      const entry = entries.find(({ account, model }) => account.id === choice.account && model.id === choice.model);
      if (entry) return allows(entry.model, choice);
      if (!all) return true;
      const i = accounts.findIndex(({ id }) => id === choice.account);
      return i >= 0 && !lists[i]?.value;
    },
    loading: (!all && !error) || lists.some(({ value, error }) => !value && !error),
    failed: !!error || lists.some(({ error }) => error),
    refresh() {
      live.refresh(accountList(project));
      for (const query of queries) live.refresh(query);
    },
  };
}

export const sameChoice = (a: Choice | undefined, b: Choice | undefined) =>
  a?.account === b?.account && a?.model === b?.model && a?.reasoning === b?.reasoning && !!a?.persistent === !!b?.persistent;

/** The levels to offer, with "persistent" as the last one, and the one to show. */
export function reasoningOf(model: Model, assigned?: Choice) {
  const levels = [...(model.reasoning ?? []), ...(model.persistent ? ["persistent"] : [])];
  const wanted = assigned?.persistent ? "persistent" : assigned?.reasoning;
  const effort = [wanted, "high", model.default_reasoning, levels[0]].find((level) => level && levels.includes(level));
  return { levels, effort };
}

/** Whether the project may use the settings of a choice. What is not known yet counts as allowed, because Core checks it. */
export function allows(model: Model, choice: Choice) {
  if (choice.persistent) return model.persistent !== false;
  if (choice.reasoning) return model.reasoning === null || model.reasoning.includes(choice.reasoning);
  return !model.requires_reasoning;
}

export const choiceOf = ({ account, model }: Entry, effort: string | undefined): Choice => ({
  account: account.id,
  model: model.id,
  ...(effort === "persistent" ? { persistent: true } : effort ? { reasoning: effort } : {}),
});
