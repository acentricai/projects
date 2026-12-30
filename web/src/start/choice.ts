// Which models a new project may use, and which one its Manager gets. Nothing is
// saved before the project is created.
import type { Account, Model } from "../api/generated.ts";
import type { ModelGrants } from "../project/ModelRow.tsx";
import type { ProviderId } from "../ui/providers.ts";

export type DraftAccount = Account & {
  loading: boolean;
  /** The models could not be read. */
  failed: boolean;
  /** Undefined until they were read once. */
  models?: Model[];
  grants: ModelGrants;
  /** What was allowed at some time, to restore its settings. */
  earlier: ModelGrants;
};

/** The first provider that has an allowed model wins, and this model within it. */
const preferred: [ProviderId, string][] = [
  ["codex", "gpt-6.3-astra"],
  ["claude", "claude-opus-5-6"],
  ["antigravity", "gemini-4-neon"],
];

/** Allows everything at first. Reading again allows nothing new and undoes no edit. */
export function withModels(account: DraftAccount, models: Model[]): DraftAccount {
  const known = models.filter(({ id }) => !account.models || Object.hasOwn(account.grants, id));
  const grants = Object.fromEntries(known.map(({ id }) => [id, account.grants[id] ?? {}]));
  return { ...account, loading: false, failed: false, models, grants };
}

export const allowedModels = ({ loading, failed, models = [], grants }: DraftAccount) =>
  loading || failed ? [] : models.filter(({ id }) => Object.hasOwn(grants, id));

export type Wish = { account: string; model?: string };

/** The Manager's account and model: what the person chose if it is still allowed, or a suggestion. */
export function chooseManager(accounts: DraftAccount[], wish?: Wish) {
  const enabled = accounts.filter((a) => allowedModels(a).length);
  const account =
    enabled.find(({ id }) => id === wish?.account) ??
    preferred.map(([provider]) => enabled.find((a) => a.provider === provider)).find(Boolean);
  if (!account) return { enabled };
  const models = allowedModels(account);
  const best = preferred.find(([provider]) => provider === account.provider)?.[1];
  const model =
    models.find(({ id }) => wish?.account === account.id && id === wish.model) ??
    models.find(({ id }) => id === best) ??
    models.find((m) => m.is_default) ??
    models[0];
  return { enabled, account, models, model };
}
