import { Fragment, lazy, memo, Suspense, useLayoutEffect, useRef } from "react";
import { Check, Copy, Paperclip } from "lucide-react";
import type { AbandonedTurn, Message as ChatMessage, MemberRole } from "../api/generated.ts";
import { ScrollFade, useCopy } from "../ui/index.ts";
import "./conversation.css";
import { useFollow } from "./use-follow.ts";
import { useRead } from "./use-read.ts";

// A tab that was open during an upgrade can ask for a file that is gone. Then it shows plain text.
export const preloadMarkdown = () => import("./Markdown.tsx").catch(() => ({ default: PlainText }));
const Reply = lazy(preloadMarkdown);

const PlainText = memo(({ text }: { text: string }) => <p className="message-text">{text}</p>);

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
    <div className="message-entry" data-message={m.number}>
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
            <Reply text={m.content} project={project} />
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
    </div>
  );
});

export const Conversation = memo(function Conversation({
  project,
  role,
  messages,
  abandoned,
  unread,
  lastSent,
  read,
  earlier,
  loadingOlder,
}: {
  project: string;
  role: MemberRole;
  messages: ChatMessage[];
  abandoned: AbandonedTurn[];
  unread: number;
  /** The number of the last message sent from this screen. */
  lastSent: number;
  read: (number: number) => void;
  earlier?: () => void;
  loadingOlder: boolean;
}) {
  const column = useRef<HTMLDivElement>(null);
  // A member that only worked for the Manager can have a turn given up before its first message here.
  const last = messages.at(-1)?.number ?? 0;
  /** The turns that somebody gave up after this message and before the next one. */
  const continued = (i: number) =>
    abandoned
      .filter(({ after }) => after >= (messages[i]?.number ?? 0) && after < (messages[i + 1]?.number ?? Infinity))
      .map(({ turn, at, subagent }) => (
        <p key={turn} className="chat-continued" title={new Date(at).toLocaleString()}>
          {subagent ? `Continued without this turn of ${subagent}` : "Continued without this turn"}
        </p>
      ));
  const { handlers, follow } = useFollow(column, last);
  useRead(column, unread, read);
  const anchor = useRef<{ number: number; offset: number } | null>(null);
  const releaseAnchor = useRef<(() => void) | null>(null);
  const first = messages[0]?.number ?? 0;
  useLayoutEffect(() => {
    const col = column.current;
    const el = col?.parentElement;
    const before = anchor.current;
    if (!before || !col || !el || first === before.number) return;
    anchor.current = null;
    const target = col.querySelector<HTMLElement>(
      `[data-message="${before.number}"]`,
    );
    if (!target) return;

    let expectedTop = el.scrollTop;
    let frame = 0;
    let quiet = 0;

    const pin = () => {
      const delta =
        target.getBoundingClientRect().top -
        el.getBoundingClientRect().top -
        before.offset;
      if (Math.abs(delta) > 0.5) {
        el.scrollTop += delta;
        expectedTop = el.scrollTop;
        return true;
      }
      return false;
    };

    const stop = () => {
      cancelAnimationFrame(frame);
      observer.disconnect();
      el.removeEventListener("scroll", onScroll);
      el.removeEventListener("wheel", stop);
      el.removeEventListener("touchmove", stop);
      el.removeEventListener("pointerdown", stop);
      el.removeEventListener("keydown", stop);
      if (releaseAnchor.current === stop) releaseAnchor.current = null;
    };

    const onScroll = () => {
      const atBottom = el.scrollHeight - el.clientHeight - el.scrollTop <= 1;
      if (!atBottom && Math.abs(el.scrollTop - expectedTop) > 1) stop();
    };

    const settle = () => {
      if (pin()) {
        quiet = 0;
        frame = requestAnimationFrame(settle);
      } else if (++quiet < 3) {
        frame = requestAnimationFrame(settle);
      } else {
        frame = 0;
      }
    };

    // Content-visibility entries near the viewport switch from estimated to real
    // heights after layout; keep the previous first message pinned until scroll.
    const observer = new ResizeObserver(() => {
      if (pin() && !frame) {
        quiet = 0;
        frame = requestAnimationFrame(settle);
      }
    });

    pin();
    observer.observe(col);
    el.addEventListener("scroll", onScroll, { passive: true });
    el.addEventListener("wheel", stop, { passive: true });
    el.addEventListener("touchmove", stop, { passive: true });
    el.addEventListener("pointerdown", stop, { passive: true });
    el.addEventListener("keydown", stop);
    releaseAnchor.current = stop;
    frame = requestAnimationFrame(settle);
    return stop;
  }, [first]);
  useLayoutEffect(() => {
    // A send from another device must not pull us out of scrollback.
    if (lastSent) {
      releaseAnchor.current?.();
      follow();
    }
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
              releaseAnchor.current?.();
              const col = column.current!;
              const el = col.parentElement!;
              const target = col.querySelector<HTMLElement>(
                `[data-message="${first}"]`,
              );
              if (target) {
                anchor.current = {
                  number: first,
                  offset:
                    target.getBoundingClientRect().top -
                    el.getBoundingClientRect().top,
                };
              }
              earlier();
            }}
          >
            {loadingOlder ? "Loading…" : "Load earlier messages"}
          </button>
        )}
        {continued(-1)}
        {messages.map((message, i) => (
          <Fragment key={message.id}>
            <Message project={project} role={role} message={message} previous={messages[i - 1]?.number} />
            {continued(i)}
          </Fragment>
        ))}
      </div>
    </ScrollFade>
  );
});
