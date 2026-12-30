import { call } from "../api/client.ts";
import type { Conversation, Member, Message } from "../api/generated.ts";
import type { Query } from "../api/live.ts";

/** What is on screen: every message read so far, and the member at the same moment. */
export type Thread = {
  member: Member;
  messages: Message[];
  older: boolean;
  /**
   * The newest unread message that is among these, to report once the person sees
   * it. 0 if there is none. member.unread can already be about a later message.
   */
  unread: number;
};

export type Read = (cursor: { before?: number; after?: number }, signal?: AbortSignal) => Promise<Conversation>;

/** The messages of one conversation that this tab has. They never change, so each is kept once, in order. */
export class History {
  #read: Read;
  #messages: Message[] = [];
  #older = false;
  // Everything up to here was read. Our own message can be ahead of it, with a
  // reply in between that this tab has not seen yet.
  #end = 0;
  #unread = 0;
  // Up to here, messages were reported as read, or a report is on its way.
  #reported = 0;
  // Bumped by trim() so an in-flight earlier() response cannot re-inflate a left thread.
  #generation = 0;

  constructor(read: Read) {
    this.#read = read;
  }

  /** Reads what is new, or the latest messages the first time. */
  async load(signal?: AbortSignal): Promise<Thread> {
    const reported = this.#reported;
    for (;;) {
      const after = this.#end || undefined;
      const page = await this.#read({ after }, signal);
      if (!after) this.#older = page.more;
      this.#end = page.messages.at(-1)?.number ?? this.#end;
      this.#add(page.messages);
      if (after && page.more) continue;
      // What was on its way when this began may have arrived since.
      this.#unread = page.member.unread > reported ? page.member.unread : 0;
      return this.#thread(page.member);
    }
  }

  async earlier() {
    const generation = this.#generation;
    const page = await this.#read({ before: this.#messages[0]?.number });
    if (generation !== this.#generation) return this.#thread(page.member);
    this.#older = page.more;
    this.#add(page.messages);
    return this.#thread(page.member);
  }

  /** Keeps only the newest limit messages when leaving a long conversation. */
  trim(limit = 100) {
    this.#generation++;
    if (this.#messages.length <= limit) return false;
    this.#messages = this.#messages.slice(-limit);
    this.#older = true;
    return true;
  }

  /** Builds a Thread view from the retained messages and the given member. */
  snapshot(member: Member): Thread {
    return this.#thread(member);
  }

  sent(message: Message, member: Member) {
    this.#add([message]);
    return this.#thread(member);
  }

  /** Says whether to report this message as read. Each one is reported once. */
  report(number: number) {
    if (number <= this.#reported) return false;
    this.#reported = number;
    return true;
  }

  /** The report failed, but may have arrived. Only what Core still calls unread in a later load is reported again. */
  reportFailed(number: number) {
    if (this.#reported === number) this.#reported = 0;
    this.#unread = 0;
  }

  #thread(member: Member): Thread {
    const unread = this.#unread > this.#reported ? this.#unread : 0;
    return { member, messages: this.#messages, older: this.#older, unread };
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
