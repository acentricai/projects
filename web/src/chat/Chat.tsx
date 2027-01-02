import { useCallback, useEffect, useRef, useState } from "react";
import { call, CallError, explain } from "../api/client.ts";
import type { Account, Choice, Member, Stop } from "../api/generated.ts";
import type { Snapshot } from "../api/live.ts";
import { useLive, useLiveStore } from "../api/useLive.ts";
import { replaceRoute } from "../app/route.ts";
import type { Project } from "../data/projects.ts";
import { useToast } from "../ui/index.ts";
import mark from "../ui/mark.svg";
import { accountLabel, providers } from "../ui/providers.ts";
import "./chat.css";
import { Composer } from "./Composer.tsx";
import { Conversation, preloadMarkdown } from "./Conversation.tsx";
import type { Mailbox, Thread } from "./history.ts";
import { MachineNotice } from "./MachineNotice.tsx";
import { memberList } from "./members.ts";
import { ModelPicker } from "./ModelPicker.tsx";
import { sameChoice, useModels } from "./models.ts";
import type { ChatRoute } from "./Sidebar.tsx";
import { useDraft, useMailbox } from "./state.tsx";
import { StuckNotice } from "./StuckNotice.tsx";
import { Working } from "./Working.tsx";

type Props = {
  project: Project;
  route: ChatRoute;
  inert: boolean;
  /** Shows where the owner signs in to the accounts. */
  openAccounts: () => void;
};

/** One conversation. It is mounted anew for every address. inert: something covers it. */
export function Chat(props: Props) {
  const { project, route } = props;
  if (route.at === "new-member") return <Room {...props} thread={{}} />;
  return <Existing {...props} member={route.at === "manager" ? project.manager : route.member} />;
}

function Existing(props: Props & { member: string }) {
  const { project, route, member } = props;
  const live = useLiveStore();
  const mailbox = useMailbox(project.id, member);
  const thread = useLive(mailbox.query);
  const missing = route.at === "member" && (thread.error?.code === "not_found" || member === project.manager);
  useEffect(() => {
    void preloadMarkdown();
  }, []);
  useEffect(
    () => () => {
      if (mailbox.history.trim()) {
        live.patch(mailbox.query, (last) => last && mailbox.history.snapshot(last.member));
      }
    },
    [live, mailbox],
  );
  useEffect(() => {
    if (!missing) return;
    if (thread.error?.code === "not_found") {
      live.edit(memberList(project.id), (all) => all?.filter(({ id }) => id !== member));
    }
    replaceRoute({ at: "manager" }, route);
  }, [missing]);
  return <Room {...props} mailbox={mailbox} thread={thread} />;
}

function stopText({ role }: Member, { reason, until }: Stop) {
  switch (reason) {
    case "paused":
      return role === "manager" ? "Manager paused." : "Member paused.";
    case "ready":
      return "Ready to resume with the selected model.";
    case "limit_reached":
      return until
        ? `Usage limit reached. Resuming ${new Date(until).toLocaleString()}.`
        : "Usage limit reached. Waiting for the provider to reset.";
    case "retrying":
      return "Waiting to reconnect to the provider.";
    case "checking":
      return "Checking how the last turn ended.";
    case "selection_denied":
    case "model_unavailable":
      return "Choose an available model to continue.";
    case "provider_unavailable":
      return "The provider is unavailable.";
    case "archive_unavailable":
      return "Couldn’t reach the conversation archive.";
    case "images_unavailable":
      return "Couldn’t load the attached images.";
    default:
      return "The agent couldn’t continue.";
  }
}

function signInText(account: Account) {
  if (account.state === "signed_out") return accountLabel(account) + " is signed out.";
  if (account.state === "identity_mismatch") return accountLabel(account) + " is signed in as somebody else.";
}

const refusals: Record<NonNullable<Stop["account"]>, string> = {
  on_hold: "it’s on hold",
  unverified: "it has to be verified first",
  not_allowed: "its organization doesn’t allow this use",
};

function refusedText({ account: refusal }: Stop, account?: Account) {
  if (refusal) {
    const name = account ? providers[account.provider].name : "The provider";
    return `${account ? accountLabel(account) + ": " : ""}${name} doesn’t accept this account because ${refusals[refusal]}. Choose another account or fix it with ${account ? name : "the provider"}.`;
  }
  const signedOut = account && signInText(account);
  if (signedOut) return signedOut + " Sign in again, then resume.";
  return (account ? accountLabel(account) + ": " : "") + "The provider refused the account. Sign in to it again, then resume.";
}

/** Messages and composer. Keeps composer state in RoomFooter so typing never re-renders Conversation. */
function Room({ project, route, inert, openAccounts, mailbox, thread: { value: thread, error } }: Props & { mailbox?: Mailbox; thread: Snapshot<Thread> }) {
  const live = useLiveStore();
  const notify = useToast();
  const [loadingOlder, setLoadingOlder] = useState(false);
  const loadingOlderRef = useRef(false);
  const mounted = useRef(true);
  const [lastSent, setLastSent] = useState(0);

  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);

  const member = thread?.member;
  const isNew = !mailbox;
  const memberId = route.at === "member" ? route.member : project.manager;

  const earlier = useCallback(async () => {
    if (!mailbox || loadingOlderRef.current) return;
    loadingOlderRef.current = true;
    setLoadingOlder(true);
    try {
      const next = await mailbox.history.earlier();
      if (mounted.current) live.edit(mailbox.query, () => next);
    } catch (error) {
      const code = error instanceof CallError ? error.code : undefined;
      if (code === "not_found") {
        live.refresh(memberList(project.id));
        live.refresh(mailbox.query);
      }
      if (code !== "signed_out") {
        notify(
          explain(error, {
            not_found: "This member no longer exists.",
          }),
          true,
        );
      }
    } finally {
      loadingOlderRef.current = false;
      if (mounted.current) setLoadingOlder(false);
    }
  }, [live, mailbox, notify, project.id]);

  /** Reports a message as read. Core hears it again only if it still calls the message unread. */
  const read = useCallback(
    (number: number) => {
      if (!mailbox?.history.report(number)) return;
      void (async () => {
        try {
          await call("PUT /v1/projects/{project}/members/{member}/read", { params: { project: project.id, member: memberId }, body: { number } });
          const seen = (m: Member) => (m.unread <= number ? { ...m, unread: 0 } : m);
          live.edit(memberList(project.id), (all) => all?.map((m) => (m.id === memberId ? seen(m) : m)));
        } catch {
          setTimeout(() => {
            mailbox.history.reportFailed(number);
            live.edit(mailbox.query, (last) => last && { ...last, unread: 0 }); // This also reads again.
          }, 5000);
        }
      })();
    },
    [live, mailbox, memberId, project.id],
  );

  return (
    <section className="project-chat" aria-label={route.at === "manager" ? "Manager" : "Member"} inert={inert}>
      {thread && (thread.messages.length || thread.abandoned.length) ? (
        <Conversation
          project={project.id}
          role={thread.member.role}
          messages={thread.messages}
          abandoned={thread.abandoned}
          unread={thread.unread}
          lastSent={lastSent}
          read={read}
          earlier={thread.older ? earlier : undefined}
          loadingOlder={loadingOlder}
        />
      ) : (
        <div className="project-chat-welcome">
          {(isNew || member) && (
            <>
              <span className="welcome-mark">
                <img src={mark} width="44" height="44" alt="" />
              </span>
              <h1>
                {isNew ? "What do you want to work on together?" : member?.role === "member" ? member.name : "Start your work in " + project.name}
              </h1>
              {isNew && <p>Somebody will think only about this, with you. If you just want it done, tell the Manager.</p>}
            </>
          )}
        </div>
      )}
      <RoomFooter
        project={project}
        route={route}
        mailbox={mailbox}
        member={member}
        error={error}
        openAccounts={openAccounts}
        onSent={setLastSent}
      />
    </section>
  );
}

/** Composer, model picker, status notices, and draft state, isolated from Conversation renders. */
function RoomFooter({
  project,
  route,
  mailbox,
  member,
  error,
  openAccounts,
  onSent,
}: {
  project: Project;
  route: ChatRoute;
  mailbox?: Mailbox;
  member?: Member;
  error?: CallError;
  openAccounts: () => void;
  onSent: (number: number) => void;
}) {
  const live = useLiveStore();
  const notify = useToast();
  const input = useRef<HTMLTextAreaElement>(null);
  const [pickerOpen, showPicker] = useState(false);
  const [resuming, setResuming] = useState(false);
  const { value: members } = useLive(memberList(project.id));
  const models = useModels(project.id);

  const isNew = !mailbox;
  const params = { project: project.id, member: route.at === "member" ? route.member : project.manager };
  const [draft, update] = useDraft(project.id, isNew ? "new" : params.member);
  const { text = "", files = [], sending = false } = draft;

  // A new member starts with the model of the Manager.
  const saved = isNew ? members?.find(({ role }) => role === "manager")?.choice : member?.choice;
  const choice = draft.choice ?? saved;
  const selected = models.entries.find(({ account, model }) => account.id === choice?.account && model.id === choice.model);

  const machine = member?.machine;
  const offline = !!error;
  const accountOf = (choice?: Choice) => models.accounts.find(({ id }) => id === choice?.account);
  // The next message uses the choice on screen, but what has stopped used the saved one.
  const next = accountOf(choice);
  const signedOut = next && signInText(next);
  // What stopped an archived member does not matter before it is back.
  const stop = member?.archived ? undefined : member?.stop;
  const refused = stop?.reason === "authentication_required";
  // The notice about the stuck turn says it better.
  const unsettled = stop?.reason === "checking" && !!member?.stuck?.some(({ subagent }) => !subagent);
  const status = member?.archived
    ? "This member is archived. Your message brings it back."
    : member && stop && !unsettled && (refused ? refusedText(stop, accountOf(saved)) : stopText(member, stop));
  const disabled = sending || resuming || offline || (!isNew && !member);

  useEffect(() => {
    if (isNew && matchMedia("(pointer: fine)").matches) input.current?.focus({ preventScroll: true });
  }, [isNew]);

  function failed(error: unknown) {
    const code = error instanceof CallError ? error.code : undefined;
    if (code === "signed_out") return;
    if (code === "denied") models.refresh();
    // Nobody can change the account or the model while it is unclear how a turn ended.
    const stuck = code === "busy" && !!member?.stuck?.length;
    if (code === "not_found") {
      live.refresh(memberList(project.id));
      if (mailbox) live.refresh(mailbox.query);
    }
    notify(
      explain(error, {
        denied: "Model access changed. Review the latest settings and try again.",
        invalid: "Check the message and files, then try again.",
        conflict: "This message was already submitted with different content.",
        // For a new member it is the project that is not ready, which Core says itself.
        ...(!isNew && {
          busy: stuck
            ? "The model can’t change yet. First choose “Continue without it” above the message."
            : "Your message wasn’t sent. The last turn hasn’t settled yet, so the model can’t change. Try again later, or send with the current model.",
        }),
        not_found: isNew ? "This project no longer exists." : "This member no longer exists.",
      }),
      true,
    );
  }

  /** Shows a member as an answer described it, here and in the sidebar. */
  function show(member: Member) {
    if (mailbox) live.edit(mailbox.query, (last) => last && { ...last, member });
    live.edit(memberList(project.id), (all) => all?.map((other) => (other.id === member.id ? member : other)));
  }

  async function send(content: string) {
    if (disabled) return;
    if (signedOut) return notify(signedOut + " Sign in, or choose another model.", true);
    if (!choice || !models.usable(choice)) {
      showPicker(true);
      notify("Choose an available model to send a message.", true);
      return;
    }
    const key = draft.attempt?.key ?? crypto.randomUUID();
    const attachments = [...(draft.attempt?.attachments ?? [])];
    // A new member keeps the model that was on screen, whatever the Manager gets meanwhile.
    // With the key, sending it again after a reload cannot make a second message.
    update({ sending: true, choice: isNew ? choice : draft.choice, attempt: { key, attachments: [...attachments] } });
    const sent = () => update({ text: "", files: [], choice: undefined, before: undefined, sending: false, attempt: undefined });
    try {
      for (const file of files.slice(attachments.length)) {
        const uploaded = await call("POST /v1/projects/{project}/attachments", {
          params: { project: project.id },
          query: { name: file.name },
          body: file,
          timeout: 180_000,
        });
        attachments.push(uploaded.id);
      }
      if (attachments.length) update({ attempt: { key, attachments: [...attachments] } });
      if (isNew) {
        const created = await call("POST /v1/projects/{project}/members", {
          params: { project: project.id },
          key,
          body: { choice, content, attachments },
        });
        sent();
        live.edit(memberList(project.id), (all) => {
          const rest = all?.filter(({ id }) => id !== created.id) ?? [];
          return rest[0]?.role === "manager" ? [rest[0], created, ...rest.slice(1)] : [created, ...rest];
        });
        replaceRoute({ at: "member", project: project.id, member: created.id }, route);
      } else if (mailbox && member) {
        const change = draft.before && draft.choice && { before: draft.before, next: draft.choice };
        const message = await call("POST /v1/projects/{project}/members/{member}/messages", {
          params,
          key,
          body: { content, attachments, change },
        });
        sent();
        live.edit(mailbox.query, (last) =>
          mailbox.history.sent(message, { ...(last?.member ?? member), choice, busy: true, archived: false, stop: undefined }),
        );
        onSent(message.number);
      }
    } catch (error) {
      const code = error instanceof CallError ? error.code : undefined;
      const current = error instanceof CallError && code === "conflict" ? (error.current as Member | undefined) : undefined;
      // Files that Core refused may have expired, and a key that belongs to something else never
      // works. The next attempt starts anew. Otherwise it repeats this one, which may have arrived.
      const anew = code === "invalid" || (code === "conflict" && !current);
      update({ sending: false, attempt: anew ? undefined : { key, attachments } });
      if (!current) return failed(error);
      update({ choice: undefined, before: undefined });
      show(current);
      notify("The model changed elsewhere. Check the current model before sending again.", true);
    }
  }

  /** Picks a model for the next message. Core hears about it only with that message. */
  function choose(next: Choice) {
    if (disabled) return;
    const changed = isNew || !sameChoice(next, saved);
    update({ choice: changed ? next : undefined, before: changed && !isNew ? saved : undefined, attempt: undefined });
  }

  async function resume() {
    setResuming(true);
    try {
      show(await call("POST /v1/projects/{project}/members/{member}/resume", { params }));
    } catch (error) {
      failed(error);
    } finally {
      setResuming(false);
    }
  }

  return (
    <>
      {/* Its room is always there, so nothing moves. It changes too often to be read out each time. */}
      {!isNew && (
        <div className="chat-now" role="status" aria-live="off">
          {member && (member.busy || member.phase) && !status && !offline && <Working member={member} />}
        </div>
      )}
      {(offline || status) && (
        <div className="chat-problem flex" role="status">
          {offline ? "Couldn’t load messages." : status}
          {offline ? (
            <button type="button" onClick={() => mailbox && live.refresh(mailbox.query)}>
              Retry
            </button>
          ) : (
            <>
              {refused && !stop?.account && (
                <button type="button" onClick={openAccounts}>
                  Sign in
                </button>
              )}
              {stop?.resume && (
                <button type="button" disabled={disabled} onClick={() => void resume()}>
                  Resume
                </button>
              )}
            </>
          )}
        </div>
      )}
      {signedOut && !(refused && choice?.account === saved?.account) && (
        <div className="chat-problem flex">
          <span role="status">{signedOut}</span>
          <button type="button" onClick={openAccounts}>
            Sign in
          </button>
        </div>
      )}
      {member?.stuck?.map((stuck) => (
        <StuckNotice
          key={stuck.turn}
          project={project.id}
          member={member.id}
          stuck={stuck}
          onChange={show}
          disabled={disabled}
          again={unsettled && !stuck.subagent && stop?.resume ? () => void resume() : undefined}
        />
      ))}
      {member && machine && (
        <MachineNotice
          project={project}
          member={member}
          machine={machine}
          onChange={(machine) => {
            if (machine) return show({ ...member, machine } as Member);
            if (mailbox) live.refresh(mailbox.query);
            live.refresh(memberList(project.id));
          }}
        />
      )}
      <Composer
        input={input}
        text={text}
        setText={(text) => update({ text, attempt: undefined })}
        files={files}
        setFiles={(files) => update({ files, attempt: undefined })}
        onSend={(content) => void send(content)}
        onSettings={() => showPicker(true)}
        disabled={disabled}
        sending={sending}
        picker={
          <ModelPicker
            project={project.id}
            open={pickerOpen}
            show={showPicker}
            models={models}
            selected={selected}
            choice={choice}
            onChange={choose}
            disabled={disabled}
          />
        }
      />
    </>
  );
}
