// Signing in to providers and GitHub. Setup and the account settings show the
// same data. Core announces every step of a sign-in as a change.
import { call } from "../api/client.ts";
import type { Account, AccountLogin, AccountSettings, GitHubLogin, GitHubSettings } from "../api/generated.ts";
import type { Query } from "../api/live.ts";
import type { ProviderId } from "../ui/providers.ts";

export const accountSettings: Query<AccountSettings> = {
  key: "accounts",
  load: (signal) => call("GET /v1/accounts", { signal }),
  changedBy: ({ kind }) => kind === "account",
};

export const gitHubSettings: Query<GitHubSettings> = {
  key: "github",
  load: (signal) => call("GET /v1/github", { signal }),
  changedBy: ({ kind }) => kind === "github",
};

export type Source = ProviderId | "github";
/** A sign-in that this browser started. */
export type Login = AccountLogin | (GitHubLogin & { provider: "github" });

/** Starts to connect a new account, or an old one again. */
export const startLogin = (provider: Source, account?: string) =>
  provider === "github"
    ? call("POST /v1/github/sign-in", { body: { account } })
    : call("POST /v1/account-logins", { body: { provider, account } });

export const submitCode = (login: string, code: string) =>
  call("POST /v1/account-logins/{login}", { params: { login }, body: { code } });

export const cancelLogin = ({ provider, id: login }: Login) =>
  provider === "github"
    ? call("DELETE /v1/github/sign-in/{login}", { params: { login } })
    : call("DELETE /v1/account-logins/{login}", { params: { login } });

/** Asks the provider who is signed in. Core answers for up to 20 seconds. */
export const checkAccount = (account: string) => call("GET /v1/accounts/{account}", { params: { account } });

/** The list with one account as Core returned it, or without it. */
export const withAccount = (id: string, next?: Account) => (list?: AccountSettings) =>
  list && { ...list, accounts: list.accounts.flatMap((a) => (a.id !== id ? [a] : next ? [next] : [])) };
