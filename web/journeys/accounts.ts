// What Core knows about accounts, Boat, GitHub and own computers, for the journeys
// of the screens that connect them and choose between them.
import type {
  Account,
  AccountSettings,
  AccountSignIn,
  Avatar,
  BoatAccount,
  CreateProject,
  EditBoat,
  EditOwner,
  GitHubSettings,
  GitHubSignIn,
  MachineLink,
  Model,
  NewAvatar,
  PersonalMachine,
  RenameAccount,
  SetCompaction,
} from "../src/api/generated.ts";
import { fakeProject, Failure, type Fake } from "./fake.ts";

const model = (id: string, name: string, more: Partial<Model> = {}): Model => ({
  id,
  name,
  is_default: false,
  reasoning: ["low", "medium", "high"],
  requires_reasoning: false,
  persistent: false,
  ...more,
});

const names = { codex: "ChatGPT", claude: "Claude", antigravity: "Antigravity" };
export const fakeAccount = (provider: Account["provider"], name = names[provider]): Account => ({
  id: "ac-" + provider + (name === names[provider] ? "" : name.toLowerCase()),
  name,
  provider,
  state: "connected",
  email: "user@example.test",
  compaction: 0,
  revision: 1,
});

const shown = ({ gradient, picture }: NewAvatar): Avatar =>
  picture ? { picture: "data:image/png;base64," + picture } : { gradient };

/** Adds these routes to a fake. Everything is connected at first. */
export function withAccounts(fake: Fake) {
  const accounts: AccountSettings = { accounts: [fakeAccount("codex"), fakeAccount("claude"), fakeAccount("antigravity")] };
  const github: GitHubSettings = {
    accounts: [{ id: "1", name: "example-owner", connected: true }],
    access_url: "https://github.com/settings",
  };
  const models: Record<Account["provider"], Model[]> = {
    codex: [
      model("gpt-basic", "Basic", { reasoning: [] }),
      model("gpt-6.2-sol", "GPT-6.2-Sol"),
      model("gpt-6.3-astra", "GPT-6.3-Astra"),
    ],
    claude: [model("claude-haiku", "Haiku", { is_default: true }), model("claude-opus-5-6", "Default (recommended)")],
    antigravity: [model("gemini-4-neon", "Gemini 4 Neon", { reasoning: null })],
  };
  const core = {
    fake,
    accounts,
    github,
    models,
    machines: [] as PersonalMachine[],
    links: [] as MachineLink[],
    boat: { name: "boat@example.test", state: "connected", managed: false, revision: "r1" } as BoatAccount,
    /** What providers say about their accounts. */
    plan: "pro",
    /** Accounts whose provider does not answer. */
    silent: new Set<string>(),
    /** Every project that was really created, with the key of its request. */
    created: [] as { key: string; body: CreateProject }[],
    /** Run once, before or after the next project is created. Throw to fail there. */
    before: undefined as (() => void) | undefined,
    after: undefined as (() => void) | undefined,

    /** Someone finished the sign-in at the provider. */
    signedIn() {
      const { provider, account } = accounts.login!;
      delete accounts.login;
      const old = accounts.accounts.find((a) => a.id === account);
      if (old) {
        Object.assign(old, { state: "connected", plan: core.plan });
        return changed("account");
      }
      const count = accounts.accounts.filter((a) => a.provider === provider).length;
      accounts.accounts.push(fakeAccount(provider, count ? "Account " + (count + 1) : undefined));
      changed("account");
    },
    authorized(name = "example-owner") {
      const old = github.accounts.find((a) => a.id === github.login!.account);
      delete github.login;
      if (old) old.connected = true;
      else github.accounts.push({ id: String(github.accounts.length + 1), name, connected: true });
      changed("github");
    },
    /** A new installation. */
    empty() {
      accounts.accounts = [];
      github.accounts = [];
      fake.owner.name = "";
      core.boat = { ...core.boat, name: "", state: "disconnected" };
      fake.setup = { accounts: false, boat: false, github: false, owner: false };
    },
  };

  function changed(kind: "account" | "github") {
    fake.setup.accounts = accounts.accounts.length > 0;
    fake.setup.github = github.accounts.some((a) => a.connected);
    fake.changed(kind, kind === "github" ? "settings" : "any");
  }

  let logins = 0;
  const { routes } = fake;
  routes.set("GET /v1/accounts", () => accounts);
  routes.set("GET /v1/github", () => github);
  routes.set("GET /v1/personal-machines", () => core.machines);
  for (const provider of ["codex", "claude", "antigravity"] as const) {
    const path = "GET /v1/accounts/ac-" + provider + "/models";
    routes.set(path, () => models[provider]);
    for (const m of models[provider]) routes.set(path + "/" + m.id, () => ({ ...m, reasoning: m.reasoning ?? ["low", "high"] }));
  }

  routes.set("POST /v1/account-logins", ({ body }) => {
    const { provider, account } = body as AccountSignIn;
    if (accounts.login && accounts.login.status !== "failed") throw new Failure("conflict");
    const id = "login-" + ++logins;
    accounts.login =
      provider === "codex"
        ? { id, provider, account, flow: "device_code", status: "waiting", url: fake.origin + "/pair", user_code: "TEST-CODE" }
        : { id, provider, account, flow: "code", status: "waiting", url: fake.origin + "/pair" };
    routes.set("DELETE /v1/account-logins/" + id, () => {
      delete accounts.login;
      changed("account");
    });
    routes.set("POST /v1/account-logins/" + id, ({ body }) => {
      if ((body as { code: string }).code === "approved") return core.signedIn();
      accounts.login!.problem = "invalid_code";
      changed("account");
    });
    changed("account");
  });
  const account = (id = "") => {
    const found = accounts.accounts.find((a) => a.id === id);
    if (!found) throw new Failure("not_found");
    return found;
  };
  const edit = (id: string | undefined, revision: number, change: Partial<Account>) => {
    const found = account(id);
    if (revision !== found.revision) throw new Failure("conflict", found);
    Object.assign(found, change, { revision: revision + 1 });
    changed("account");
    return found;
  };
  routes.set("GET /v1/accounts/{account}", ({ params }) => {
    if (core.silent.has(params.account!)) throw new Failure("unavailable");
    const found = account(params.account);
    if (found.state !== "signed_out" && found.plan !== core.plan) {
      Object.assign(found, { state: "connected", plan: core.plan });
      changed("account");
    }
    return found;
  });
  routes.set("PATCH /v1/accounts/{account}", ({ params, body }) => {
    const { revision, name } = body as RenameAccount;
    return edit(params.account, revision, { name });
  });
  routes.set("PUT /v1/accounts/{account}/compaction", ({ params, body }) => {
    const { revision, tokens } = body as SetCompaction;
    return edit(params.account, revision, { compaction: tokens });
  });
  routes.set("POST /v1/accounts/{account}/sign-out", ({ params }) => {
    const found = Object.assign(account(params.account), { state: "signed_out" });
    changed("account");
    return found;
  });
  routes.set("DELETE /v1/accounts/{account}", ({ params }) => {
    accounts.accounts.splice(accounts.accounts.indexOf(account(params.account)), 1);
    changed("account");
  });
  routes.set("POST /v1/github/check", () => github);
  routes.set("POST /v1/github/sign-in", ({ body }) => {
    if (github.login) throw new Failure("conflict");
    const id = "login-" + ++logins;
    github.login = { id, account: (body as GitHubSignIn).account, status: "waiting", url: fake.origin + "/pair", user_code: "HUB-CODE" };
    routes.set("DELETE /v1/github/sign-in/" + id, () => {
      delete github.login;
      changed("github");
    });
    changed("github");
  });
  routes.set("DELETE /v1/github/{account}", ({ params, query }) => {
    const others = github.accounts.filter((a) => a.id !== params.account);
    if (others.find((a) => a.connected)?.id !== query.get("next")) throw new Failure("conflict");
    github.accounts = others;
    changed("github");
  });
  routes.set("GET /v1/boat", () => core.boat);
  routes.set("PUT /v1/boat", ({ body }) => {
    const { key, revision } = body as EditBoat;
    if (revision !== core.boat.revision || key === "boat_other") throw new Failure("conflict");
    if (core.boat.managed || !["boat_testonly", "boat_replacement"].includes(key)) throw new Failure("denied");
    fake.setup.boat = true;
    fake.changed("machine", "boat");
    core.boat = { name: "boat@example.test", state: "connected", managed: false, revision: revision + "+" };
    return core.boat;
  });
  routes.set("GET /v1/machine-links", () => core.links);
  routes.set("POST /v1/machine-links", () => {
    const command = `curl -H 'Authorization: Bearer mh_TEST' ${fake.origin}/machine/install | sh`;
    core.links = [{ id: "mc-" + ++logins, command, expires_at: new Date(Date.now() + 600_000).toISOString() }];
    return core.links[0];
  });
  routes.set("DELETE /v1/machine-links/{link}", () => void (core.links = []));
  routes.set("DELETE /v1/personal-machines/{machine}", ({ params }) => {
    core.machines = core.machines.filter((m) => m.id !== params.machine);
    fake.changed("machine", params.machine!);
  });
  routes.set("PATCH /v1/owner", ({ body }) => {
    const { revision, name = fake.owner.name, timezone = fake.owner.timezone, avatar } = body as EditOwner;
    if (revision !== fake.owner.revision) throw new Failure("conflict", fake.owner);
    fake.owner = { name, timezone, revision: revision + 1, avatar: avatar ? shown(avatar) : fake.owner.avatar };
    fake.setup.owner = !!name;
    fake.changed("owner", "owner");
    return fake.owner;
  });

  // As Core does it: the same key and request give the first result, others a conflict.
  const receipts = new Map<string, { body: string; id: string }>();
  routes.set("POST /v1/projects", ({ body: input, key = "" }) => {
    const body = input as CreateProject;
    const { before, after } = core;
    core.before = core.after = undefined;
    before?.();
    let receipt = receipts.get(key);
    if (receipt && receipt.body !== JSON.stringify(body)) throw new Failure("conflict");
    if (!receipt) {
      const id = "pr-new" + core.created.push({ key, body });
      const avatar = shown(body.avatar ?? { gradient: 0 });
      receipt = { body: JSON.stringify(body), id };
      receipts.set(key, receipt);
      fake.projects.push({ ...fakeProject(id, body.name), avatar });
      if (key === "first-project") fake.setup.first_project = id;
      fake.changed("project", id);
    }
    after?.();
    const project = fake.projects.find(({ id }) => id === receipt.id);
    if (!project) throw new Failure("not_found");
    return project;
  });
  return core;
}
