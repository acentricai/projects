import { call } from "../api/client.ts";
import type { Conversation, Member, Message } from "../api/generated.ts";
import type { Query } from "../api/live.ts";

/** What is on screen: every message read so far, and the member at the same moment. */
export type Thread = { member: Member; messages: Message[]; older: boolean };

export type Read = (cursor: { before?: number; after?: number }, signal?: AbortSignal) => Promise<Conversation>;

/** The messages of one conversation that this tab has. They never change, so each is kept once, in order. */
export class History {
  #read: Read;
  #messages: Message[] = [];
  #older = false;
  // Everything up to here was read. Our own message can be ahead of it, with a
  // reply in between that this tab has not seen yet.
  #end = 0;

  constructor(read: Read) {
    this.#read = read;
  }

  /** Reads what is new, or the latest messages the first time. */
  async load(signal?: AbortSignal): Promise<Thread> {
    for (;;) {
      const after = this.#end || undefined;
      const page = await this.#read({ after }, signal);
      if (!after) this.#older = page.more;
      this.#end = page.messages.at(-1)?.number ?? this.#end;
      this.#add(page.messages);
      if (!after || !page.more) return this.#thread(page.member);
    }
  }

  async earlier() {
    const page = await this.#read({ before: this.#messages[0]?.number });
    this.#older = page.more;
    this.#add(page.messages);
    return this.#thread(page.member);
  }

  sent(message: Message, member: Member) {
    this.#add([message]);
    return this.#thread(member);
  }

  #thread(member: Member): Thread {
    return { member, messages: this.#messages, older: this.#older };
  }

  #add(messages: Message[]) {
    const known = new Set(this.#messages.map((m) => m.id));
    const added = messages.filter((m) => !known.has(m.id));
    if (added.length) this.#messages = [...this.#messages, ...added].sort((a, b) => a.number - b.number);
  }
}

export type Mailbox = { history: History; query: Query<Thread> };

export function openMailbox(project: string, member: string): Mailbox {
  const history = new History((query, signal) =>
    call("GET /v1/projects/{project}/members/{member}/messages", { params: { project, member }, query, signal }),
  );
  return {
    history,
    query: {
      key: `conversation/${project}/${member}`,
      load: (signal) => history.load(signal),
      changedBy: ({ kind, id }) => kind === "member" && (!id || id === member),
    },
  };
}
