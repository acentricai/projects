// What Core knows about accounts, Boat, GitHub and own computers, for the journeys
// of the screens that connect them and choose between them.
import type {
  Account,
  AccountSettings,
  AccountSignIn,
  CreateProject,
  EditBoat,
  EditOwner,
  GitHubSettings,
  Model,
  PersonalMachine,
} from "../src/api/generated.ts";
import { fakeProject, Refusal, type Fake } from "./fake.ts";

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
    /** Every project that was really created, with the key of its request. */
    created: [] as { key: string; body: CreateProject }[],
    /** Run once, before or after the next project is created. Throw to fail there. */
    before: undefined as (() => void) | undefined,
    after: undefined as (() => void) | undefined,

    /** Someone finished the sign-in at the provider. */
    signedIn() {
      const { provider } = accounts.login!;
      delete accounts.login;
      const count = accounts.accounts.filter((a) => a.provider === provider).length;
      accounts.accounts.push(fakeAccount(provider, count ? "Account " + (count + 1) : undefined));
      changed("account");
    },
    authorized() {
      delete github.login;
      github.accounts.push({ id: String(github.accounts.length + 1), name: "example-owner", connected: true });
      changed("github");
    },
    /** A new installation. */
    empty() {
      accounts.accounts = [];
      github.accounts = [];
      fake.owner.name = "";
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

  routes.set("POST /v1/account-logins", (_, body) => {
    const { provider } = body as AccountSignIn;
    if (accounts.login) throw new Refusal("conflict", "a sign-in is already in progress");
    const id = "login-" + ++logins;
    accounts.login =
      provider === "codex"
        ? { id, provider, flow: "device_code", status: "waiting", url: fake.origin + "/pair", user_code: "TEST-CODE" }
        : { id, provider, flow: "code", status: "waiting", url: fake.origin + "/pair" };
    routes.set("DELETE /v1/account-logins/" + id, () => {
      delete accounts.login;
      changed("account");
    });
    routes.set("POST /v1/account-logins/" + id, (_, body) => {
      if ((body as { code: string }).code === "approved") return core.signedIn();
      accounts.login!.problem = "invalid_code";
      changed("account");
    });
    changed("account");
  });
  routes.set("POST /v1/github/sign-in", () => {
    if (github.login) throw new Refusal("conflict", "a GitHub sign-in is already in progress");
    const id = "login-" + ++logins;
    github.login = { id, status: "waiting", url: fake.origin + "/pair", user_code: "HUB-CODE" };
    routes.set("DELETE /v1/github/sign-in/" + id, () => {
      delete github.login;
      changed("github");
    });
    changed("github");
  });
  routes.set("GET /v1/boat", () => ({ name: "", state: "disconnected", managed: false, revision: "r1" }));
  routes.set("PUT /v1/boat", (_, body) => {
    const { key, revision } = body as EditBoat;
    if (revision !== "r1") throw new Refusal("conflict");
    if (key !== "boat_testonly") throw new Refusal("denied", "Boat rejected this key");
    fake.setup.boat = true;
    return { name: "Test", state: "connected", managed: false, revision: "r2" };
  });
  routes.set("PATCH /v1/owner", (_, body) => {
    const { revision, name = fake.owner.name, timezone = "UTC" } = body as EditOwner;
    if (revision !== fake.owner.revision) throw new Refusal("conflict");
    Object.assign(fake.owner, { name, timezone, revision: revision + 1 });
    fake.setup.owner = !!name;
    fake.changed("owner", "owner");
    return fake.owner;
  });

  // As Core does it: the same key and request give the first result, others a conflict.
  const receipts = new Map<string, { body: string; id: string }>();
  routes.set("POST /v1/projects", (_, input, headers) => {
    const body = input as CreateProject;
    const key = String(headers["idempotency-key"]);
    const { before, after } = core;
    core.before = core.after = undefined;
    before?.();
    let receipt = receipts.get(key);
    if (receipt && receipt.body !== JSON.stringify(body)) throw new Refusal("conflict");
    if (!receipt) {
      const id = "pr-new" + core.created.push({ key, body });
      const picture = body.avatar?.picture;
      const avatar = picture ? { picture: "data:image/png;base64," + picture } : (body.avatar ?? { gradient: 0 });
      receipt = { body: JSON.stringify(body), id };
      receipts.set(key, receipt);
      fake.projects.push({ ...fakeProject(id, body.name), avatar });
      if (key === "first-project") fake.setup.first_project = id;
      fake.changed("project", id);
    }
    after?.();
    const project = fake.projects.find(({ id }) => id === receipt.id);
    if (!project) throw new Refusal("not_found", "this project was deleted");
    return project;
  });
  return core;
}
