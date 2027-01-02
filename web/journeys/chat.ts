// Members, conversations and models, as Core answers. Every member replies to
// every message, unless a test takes over with `auto = false`.
import { randomUUID } from "node:crypto";
import type { AbandonedTurn, AbandonTurn, Account, Attachment, Choice, CreateMember, MarkRead, Member, MemberMachine, Message, Model, RestartMachine, RetrySetup, SendMessage, Stop } from "../src/api/generated.ts";
import { Failure, Raw, type Call, type Fake } from "./fake.ts";

const astra: Choice = { account: "a-codex", model: "gpt-6.3-astra", reasoning: "high" };
const ready: MemberMachine = { state: "ready", restartable: true, retryable: false };

export const fakeAccount = (id: string, provider: Account["provider"], name: string, email = "user@example.test"): Account => ({
  id,
  provider,
  name,
  email,
  state: "connected",
  compaction: 0,
  revision: 1,
});

export const fakeModel = (id: string, name: string, more: Partial<Model> = {}): Model => ({
  id,
  name,
  is_default: false,
  reasoning: ["low", "medium", "high"],
  requires_reasoning: false,
  persistent: false,
  ...more,
});

export function fakeChat(fake: Fake) {
  const files = new Map<string, Attachment & { content: string; used?: boolean }>();
  const receipts = new Map<string, unknown>();
  let next = 1;

  const chat = {
    /** By project, the Manager first, then the newest first. */
    members: new Map<string, Member[]>(),
    messages: new Map<string, Message[]>(),
    accounts: [
      fakeAccount("a-codex", "codex", "ChatGPT"),
      fakeAccount("a-claude", "claude", "Claude"),
      fakeAccount("a-agy", "antigravity", "Antigravity"),
    ],
    /** By account. Undefined: the provider does not answer. */
    models: new Map<string, Model[] | undefined>([
      ["a-codex", [fakeModel("gpt-6.3-astra", "GPT-6.3-Astra", { persistent: true }), fakeModel("basic", "Basic", { reasoning: [] })]],
      ["a-claude", [fakeModel("claude-opus-5-6", "Default (recommended)")]],
      ["a-agy", [fakeModel("gemini-4-neon", "Gemini 4 Neon", { reasoning: null })]],
    ]),
    /** Members reply by themselves. */
    auto: true,
    /** The most messages in one page. */
    page: 50,
    /** Every message that a browser sent, with its key, also the repeated ones. */
    sent: [] as { key?: string; body: SendMessage | CreateMember }[],
    reads: [] as { member: string; number: number }[],
    /** The members that a browser took off the list of topics, also the repeated ones. */
    removed: [] as string[],
    uploads: 0,
    /** The keys of the restarts that people asked for. */
    restarts: [] as string[],
    /** The turns that people continued without, one for each request. */
    abandoned: [] as string[],
    /** By member, where the conversation says so. */
    continued: new Map<string, AbandonedTurn[]>(),
    /** The retries of a failed setup, one for each key. */
    retries: new Map<string, { member: string; body: unknown }>(),
    /** Whether a setup script ran, or the failure came before it. */
    scriptRan: true,
    /** A retry fails before anybody sees that it runs. */
    failsAgain: false,

    manager: (project = fake.projects[0]!.id) => list(project)[0]!,
    add(project: string, name: string, more: Partial<Member> = {}) {
      const member: Member = {
        id: "mb-" + randomUUID().replaceAll("-", ""),
        role: "member",
        name,
        archived: false,
        choice: astra,
        busy: false,
        machine: ready,
        unread: 0,
        revision: 1,
        ...more,
      };
      list(project).splice(1, 0, member);
      fake.changed("member", member.id);
      return member;
    },
    set(member: Member, change: Partial<Member> & { stop?: Stop }) {
      Object.assign(member, change, change.archived && { topic_since: undefined });
      fake.changed("member", member.id);
    },
    /** The member writes to the owner. */
    reply(member: Member, content: string, to?: Message) {
      const message = add(member, { from: "member", content, reply: to && { number: to.number, excerpt: to.content.slice(0, 160) } });
      chat.set(member, { unread: message.number, busy: false });
      return message;
    },
    /** The owner writes from somewhere else. */
    write(member: Member, content: string) {
      const message = add(member, { from: "owner", content });
      fake.changed("member", member.id);
      return message;
    },
  };

  function list(project: string) {
    const owner = fake.projects.find(({ id }) => id === project);
    if (!owner) throw new Failure("not_found");
    let members = chat.members.get(project);
    if (!members) {
      members = [{ id: owner.manager, role: "manager", name: "Manager", archived: false, choice: astra, revision: 1, busy: false, machine: ready, unread: 0 }];
      chat.members.set(project, members);
    }
    return members;
  }

  function find({ params }: Call) {
    const member = list(params.project!).find(({ id }) => id === params.member);
    if (!member) throw new Failure("not_found");
    return member;
  }

  function add(member: Member, message: Pick<Message, "from" | "content"> & Partial<Message>) {
    const full = { id: "msg-" + next, number: next++, sent_at: new Date().toISOString(), attachments: [], ...message };
    chat.messages.set(member.id, [...(chat.messages.get(member.id) ?? []), full]);
    member.last_active = full.sent_at;
    if (member.role !== "manager") member.topic_since ??= full.sent_at;
    return full;
  }

  function receive(member: Member, { content, attachments = [] }: SendMessage) {
    const claimed = attachments.map((id) => {
      const file = files.get(id);
      if (!file || file.used) throw new Failure("invalid");
      return file;
    });
    for (const file of claimed) file.used = true;
    const shown = claimed.map(({ id, name, kind, size }) => ({ id, name, kind, size }));
    const message = add(member, { from: "owner", content, attachments: shown });
    chat.set(member, { busy: true, archived: false, stop: undefined });
    const { model } = member.choice;
    if (chat.auto)
      setTimeout(() => chat.reply(member, `**Received** your message about ${content}.\n\nThis reply came through ${model}.`, message), 150);
    return message;
  }

  function retry(member: Member, { key, body }: Call) {
    if (!key || ((body as RetrySetup).use_project_setup && !chat.scriptRan)) throw new Failure("invalid");
    const before = chat.retries.get(key);
    if (before && JSON.stringify(before.body) !== JSON.stringify(body)) throw new Failure("conflict");
    if (before) return member.machine;
    chat.retries.set(key, { member: member.id, body });
    chat.set(member, { machine: chat.failsAgain ? { ...member.machine } : { state: "starting", restartable: false, retryable: false } });
    return member.machine;
  }

  /** The same key gives the same answer and has no second effect. */
  function once<T>({ key, body }: Call, effect: () => T): T {
    chat.sent.push({ key, body: body as SendMessage });
    if (!key) throw new Failure("invalid");
    if (!receipts.has(key)) receipts.set(key, structuredClone(effect()));
    return receipts.get(key) as T;
  }

  const routes: Record<string, (call: Call) => unknown> = {
    "GET /v1/projects/{project}/members": ({ params }) => list(params.project!),
    "POST /v1/projects/{project}/members": (call) =>
      once(call, () => {
        const body = call.body as CreateMember;
        const member = chat.add(call.params.project!, body.content.slice(0, 60), { choice: body.choice });
        receive(member, body);
        return member;
      }),
    "GET /v1/projects/{project}/members/{member}/messages": (call) => {
      const member = find(call);
      const all = chat.messages.get(member.id) ?? [];
      const [after, before] = ["after", "before"].map((name) => Number(call.query.get(name)));
      const left = all.filter(({ number }) => (after ? number > after : !before || number < before));
      const messages = after ? left.slice(0, chat.page) : left.slice(-chat.page);
      const more = messages.length < left.length;
      // Each belongs to the page with the messages around it.
      const from = after || (more ? messages[0]!.number : 0);
      const to = after ? (more ? messages.at(-1)!.number : Infinity) : before || Infinity;
      const abandoned = (chat.continued.get(member.id) ?? []).filter((turn) => turn.after >= from && turn.after < to);
      return { member, messages, more, ...(abandoned.length && { abandoned }) };
    },
    "POST /v1/projects/{project}/members/{member}/messages": (call) =>
      once(call, () => {
        const member = find(call);
        const { change } = call.body as SendMessage;
        if (change && JSON.stringify(change.before) !== JSON.stringify(member.choice)) throw new Failure("conflict", member);
        if (change && member.stuck) throw new Failure("busy");
        if (change) member.choice = change.next;
        return receive(member, call.body as SendMessage);
      }),
    "PUT /v1/projects/{project}/members/{member}/read": (call) => {
      const member = find(call);
      const { number } = call.body as MarkRead;
      if (!chat.messages.get(member.id)?.some((m) => m.number === number && m.from === "member")) throw new Failure("invalid");
      chat.reads.push({ member: member.id, number });
      if (number >= member.unread) chat.set(member, { unread: 0 });
    },
    "DELETE /v1/projects/{project}/members/{member}/topic": (call) => {
      const member = find(call);
      chat.removed.push(member.id);
      chat.set(member, { topic_since: undefined });
    },
    "POST /v1/projects/{project}/members/{member}/resume": (call) => {
      const member = find(call);
      chat.set(member, { stop: undefined });
      return member;
    },
    "POST /v1/projects/{project}/members/{member}/abandon": (call) => {
      const member = find(call);
      const { turn } = call.body as AbandonTurn;
      const left = member.stuck?.filter((stuck) => stuck.turn !== turn);
      const { subagent } = member.stuck?.find((stuck) => stuck.turn === turn) ?? {};
      if (left?.length !== member.stuck?.length) {
        const place = { turn, after: chat.messages.get(member.id)?.at(-1)?.number ?? 0, at: new Date().toISOString(), subagent };
        chat.continued.set(member.id, [...(chat.continued.get(member.id) ?? []), place]);
      }
      chat.abandoned.push(turn);
      chat.set(member, { stuck: left?.length ? left : undefined });
      return member;
    },
    "POST /v1/projects/{project}/members/{member}/machine/restart": ({ key, ...rest }) => {
      const member = find(rest);
      if (!key || !(rest.body as RestartMachine).confirm) throw new Failure("invalid");
      if (!chat.restarts.includes(key)) chat.restarts.push(key);
      const machine: MemberMachine = { state: "restarting", restartable: true, retryable: false };
      chat.set(member, { machine });
      return machine;
    },
    "POST /v1/projects/{project}/members/{member}/provision": (call) => retry(find(call), call),
    "POST /v1/projects/{project}/provision": (call) => {
      retry(chat.manager(call.params.project), call);
      return fake.projects.find(({ id }) => id === call.params.project);
    },
    "POST /v1/projects/{project}/attachments": ({ query, body }) => {
      const content = String(body);
      const file = { id: "att-" + ++chat.uploads, name: query.get("name")!, kind: "file" as const, size: content.length };
      files.set(file.id, { ...file, content });
      return file;
    },
    "GET /v1/projects/{project}/attachments/{attachment}": ({ params }) => {
      const file = files.get(params.attachment!);
      if (!file) throw new Failure("not_found");
      return new Raw(file.content, {
        "Content-Type": "application/octet-stream",
        "Content-Disposition": `attachment; filename="${file.name}"`,
      });
    },
    "GET /v1/projects/{project}/accounts": () => chat.accounts,
    "GET /v1/projects/{project}/accounts/{account}/models": ({ params }) => {
      const models = chat.models.get(params.account!);
      if (!models) throw new Failure("unavailable");
      return models;
    },
    "GET /v1/projects/{project}/accounts/{account}/models/{model}": ({ params }) => {
      const model = chat.models.get(params.account!)?.find(({ id }) => id === params.model);
      if (!model) throw new Failure("not_found");
      return { ...model, reasoning: model.reasoning ?? ["low", "high"] };
    },
  };
  for (const [route, handler] of Object.entries(routes)) fake.routes.set(route, handler);
  return chat;
}

export type FakeChat = ReturnType<typeof fakeChat>;
