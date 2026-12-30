import { useEffect, useRef, useState } from "react";
import { call, CallError, explain } from "../api/client.ts";
import type { Account, Choice, Member, Stop } from "../api/generated.ts";
import type { Snapshot } from "../api/live.ts";
import { useLive, useLiveStore } from "../api/useLive.ts";
import { replaceRoute } from "../app/route.ts";
import type { Project } from "../data/projects.ts";
import { useToast } from "../ui/index.ts";
import mark from "../ui/mark.svg";
import { accountLabel } from "../ui/providers.ts";
import "./chat.css";
import { Composer } from "./Composer.tsx";
import { Conversation, preloadMarkdown } from "./Conversation.tsx";
import type { Mailbox, Thread } from "./history.ts";
import { MachineNotice } from "./MachineNotice.tsx";
import { StuckNotice } from "./StuckNotice.tsx";
import { memberList } from "./members.ts";
import { ModelPicker } from "./ModelPicker.tsx";
import { allows, sameChoice, useModels } from "./models.ts";
import type { ChatRoute } from "./Sidebar.tsx";
import { useDraft, useMailbox } from "./state.tsx";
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

function refusedText(account?: Account) {
  const signedOut = account && signInText(account);
  if (signedOut) return signedOut + " Sign in again, then resume.";
  return (account ? accountLabel(account) + ": " : "") + "The provider refused the account. Sign in to it again, then resume.";
}

/** Messages and composer. Without a mailbox, sending creates the member. */
function Room({ project, route, inert, openAccounts, mailbox, thread: { value: thread, error } }: Props & { mailbox?: Mailbox; thread: Snapshot<Thread> }) {
  const live = useLiveStore();
  const notify = useToast();
  const input = useRef<HTMLTextAreaElement>(null);
  const [pickerOpen, showPicker] = useState(false);
  const [resuming, setResuming] = useState(false);
  const [loadingOlder, setLoadingOlder] = useState(false);
  const [lastSent, setLastSent] = useState(0);
  const { value: members } = useLive(memberList(project.id));
  const models = useModels(project.id);

  const member = thread?.member;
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
  const refused = member?.stop?.reason === "authentication_required";
  const status = member?.stop && (refused ? refusedText(accountOf(saved)) : stopText(member, member.stop));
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
    if (!selected || !choice || !allows(selected.model, choice)) {
      showPicker(true);
      notify("Choose an available model to send a message.", true);
      return;
    }
    const key = draft.attempt?.key ?? crypto.randomUUID();
    const attachments = [...(draft.attempt?.attachments ?? [])];
    // A new member keeps the model that was on screen, whatever the Manager gets meanwhile.
    update({ sending: true, choice: isNew ? choice : draft.choice });
    const sent = () => update({ text: "", files: [], choice: undefined, before: undefined, sending: false, attempt: undefined });
    try {
      for (const file of files.slice(attachments.length)) {
        const { id } = await call("POST /v1/projects/{project}/attachments", {
          params,
          query: { name: file.name },
          body: file,
          timeout: 180_000,
        });
        attachments.push(id);
      }
      if (!mailbox || !member) {
        const created = await call("POST /v1/projects/{project}/members", { params, key, body: { content, attachments, choice } });
        sent();
        live.edit(memberList(project.id), (all) => {
          if (!all || all.some(({ id }) => id === created.id)) return all;
          return [...all.filter(({ role }) => role === "manager"), created, ...all.filter(({ role }) => role !== "manager")];
        });
        replaceRoute({ at: "member", project: project.id, member: created.id }, route);
      } else {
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
        setLastSent(message.number);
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

  async function earlier() {
    if (!mailbox || loadingOlder) return;
    setLoadingOlder(true);
    try {
      const thread = await mailbox.history.earlier();
      live.edit(mailbox.query, () => thread);
    } catch (error) {
      failed(error);
    } finally {
      setLoadingOlder(false);
    }
  }

  /** Reports a message as read. Core hears it again only if it still calls the message unread. */
  async function read(number: number) {
    if (!mailbox?.history.report(number)) return;
    try {
      await call("PUT /v1/projects/{project}/members/{member}/read", { params, body: { number } });
      const seen = (member: Member) => (member.unread <= number ? { ...member, unread: 0 } : member);
      live.edit(memberList(project.id), (all) => all?.map((member) => (member.id === params.member ? seen(member) : member)));
    } catch {
      setTimeout(() => {
        mailbox.history.reportFailed(number);
        live.edit(mailbox.query, (last) => last && { ...last, unread: 0 }); // This also reads again.
      }, 5000);
    }
  }

  return (
    <section className="project-chat" aria-label={route.at === "manager" ? "Manager" : "Member"} inert={inert}>
      {thread?.messages.length ? (
        <Conversation
          project={project.id}
          thread={thread}
          lastSent={lastSent}
          read={(number) => void read(number)}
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
                {isNew ? "New member in " + project.name : member?.role === "member" ? member.name : "Start your work in " + project.name}
              </h1>
            </>
          )}
        </div>
      )}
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
              {refused && (
                <button type="button" onClick={openAccounts}>
                  Sign in
                </button>
              )}
              {member?.stop?.resume && !member.archived && (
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
        <StuckNotice key={stuck.turn} project={project.id} member={member.id} stuck={stuck} onChange={show} />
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
    </section>
  );
}
