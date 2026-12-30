import { lazy, memo, Suspense, useLayoutEffect, useRef } from "react";
import { Check, Copy, Paperclip } from "lucide-react";
import type { Message as ChatMessage, MemberRole } from "../api/generated.ts";
import { ScrollFade, useCopy } from "../ui/index.ts";
import "./conversation.css";
import type { Thread } from "./history.ts";
import { useFollow } from "./use-follow.ts";
import { useRead } from "./use-read.ts";

// A tab that was open during an upgrade can ask for a file that is gone. Then it shows plain text.
const Reply = lazy(() => import("./Markdown.tsx").catch(() => ({ default: PlainText })));

const PlainText = ({ text }: { text: string }) => <p className="message-text">{text}</p>;

/** "11:56 PM" today, then "Yesterday, 11:56 PM", then "Dec 20, 11:56 PM". */
function sentAt(at: string) {
  const date = new Date(at);
  const today = new Date();
  const yesterday = new Date(today);
  yesterday.setDate(today.getDate() - 1);
  const time = date.toLocaleTimeString([], {
    hour: "numeric",
    minute: "2-digit",
  });
  const isDay = (day: Date) => date.toDateString() === day.toDateString();
  if (isDay(today)) return time;
  if (isDay(yesterday)) return `Yesterday, ${time}`;
  const sameYear = date.getFullYear() === today.getFullYear();
  const day = date.toLocaleDateString([], {
    month: "short",
    day: "numeric",
    year: sameYear ? undefined : "numeric",
  });
  return `${day}, ${time}`;
}

function MessageActions({ text, at }: { text: string; at: string }) {
  const { copied, copy } = useCopy("Could not copy the message.");
  const Icon = copied ? Check : Copy;
  return (
    <div className="message-actions" data-copied={copied || undefined}>
      <time dateTime={at}>{sentAt(at)}</time>
      <button
        type="button"
        aria-label={copied ? "Message copied" : "Copy message"}
        onClick={() => copy(text)}
      >
        <Icon aria-hidden="true" />
      </button>
    </div>
  );
}

const Message = memo(function Message({
  project,
  role,
  message: m,
  previous,
}: {
  project: string;
  role: MemberRole;
  message: ChatMessage;
  /** The number of the message above. */
  previous?: number;
}) {
  const own = m.from === "owner";
  return (
    <article
      className={own ? "message-you" : "message-agent"}
      aria-label={
        own ? "You" : role === "manager" ? "Manager" : "Member"
      }
    >
      {m.reply && m.reply.number !== previous && (
        <blockquote className="reply-excerpt">{m.reply.excerpt}</blockquote>
      )}
      {own ? (
        <PlainText text={m.content} />
      ) : (
        <div className="message-body">
          <Suspense fallback={<PlainText text={m.content} />}>
            <Reply text={m.content} />
          </Suspense>
        </div>
      )}
      {!!m.attachments.length && (
        <div className="chat-files flex">
          {m.attachments.map((file) => (
            <a
              key={file.id}
              href={`/v1/projects/${project}/attachments/${file.id}`}
              download
              className="flex"
            >
              <Paperclip />
              <span>{file.name}</span>
            </a>
          ))}
        </div>
      )}
      <MessageActions text={m.content} at={m.sent_at} />
    </article>
  );
});

export function Conversation({
  project,
  thread: { member, messages, unread },
  lastSent,
  read,
  waiting,
  earlier,
  loadingOlder,
}: {
  project: string;
  thread: Thread;
  /** The number of the last message sent from this screen. */
  lastSent: number;
  read: (number: number) => void;
  waiting: boolean;
  earlier?: () => void;
  loadingOlder: boolean;
}) {
  const column = useRef<HTMLDivElement>(null);
  const last = messages.at(-1)!;
  const { handlers, follow } = useFollow(column, last.number);
  useRead(column, unread, read);
  const anchor = useRef<{ first: number; height: number; top: number } | null>(
    null,
  );
  const first = messages[0]!.number;
  useLayoutEffect(() => {
    const el = column.current?.parentElement;
    const before = anchor.current;
    if (before && el && first !== before.first) {
      el.scrollTop = before.top + el.scrollHeight - before.height;
      anchor.current = null;
    }
  }, [first]);
  useLayoutEffect(() => {
    // A send from another device must not pull us out of scrollback.
    if (lastSent) follow();
  }, [lastSent]);
  return (
    <ScrollFade
      className="conversation"
      role="region"
      aria-label="Conversation"
      tabIndex={0}
      {...handlers}
    >
      <div
        className="conversation-column"
        ref={column}
        role="log"
        aria-label="Messages"
      >
        {earlier && (
          <button
            className="chat-earlier"
            disabled={loadingOlder}
            onClick={() => {
              const el = column.current!.parentElement!;
              anchor.current = {
                first,
                height: el.scrollHeight,
                top: el.scrollTop,
              };
              earlier();
            }}
          >
            {loadingOlder ? "Loading…" : "Load earlier messages"}
          </button>
        )}
        {messages.map((message, i) => (
          <Message
            key={message.id}
            project={project}
            role={member.role}
            message={message}
            previous={messages[i - 1]?.number}
          />
        ))}
        {waiting && last.from === "owner" && (
          <span
            className="chat-wait"
            role="status"
            aria-label={
              member.role === "manager"
                ? "Waiting for the manager"
                : "Waiting for the member"
            }
          >
            <i />
            <i />
            <i />
          </span>
        )}
      </div>
    </ScrollFade>
  );
}
