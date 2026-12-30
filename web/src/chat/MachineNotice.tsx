import * as Dialog from "@radix-ui/react-dialog";
import { useEffect, useRef, useState } from "react";
import { call, CallError, explain } from "../api/client.ts";
import type { Member, MemberMachine } from "../api/generated.ts";
import type { Project } from "../data/projects.ts";
import { Button, useLasting, useToast } from "../ui/index.ts";

type Props = {
  project: Project;
  member: Member;
  machine: MemberMachine;
  /** Shows the state that Core answered with, or reads it. */
  onChange: (machine?: MemberMachine) => void;
};

function offline({ since }: MemberMachine) {
  if (!since) return "is offline";
  const at = new Date(since);
  const today = at.toDateString() === new Date().toDateString();
  return "has been offline since " + at.toLocaleString([], today ? { timeStyle: "short" } : { dateStyle: "medium", timeStyle: "short" });
}

/**
 * Says that the setup of the Machine failed, and starts it again. Or that the Machine
 * hangs, and restarts it after a question. Or that the Machine is offline.
 * Other states are no fault: a sandbox sleeps when nobody needs it.
 */
export function MachineNotice({ project, member, machine, onChange }: Props) {
  const notify = useToast();
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  // A computer connects again by itself after a restart of Core. A sandbox needs time to wake.
  const away = useLasting(machine.state === "offline" && !machine.idle, machine.restartable ? 60_000 : 5000);
  const pending = useRef<{ request: string; key: string }>(undefined);
  // The next failure is a new request, also if the answer to the last one was lost.
  useEffect(() => {
    pending.current = undefined;
  }, [machine.state, !machine.reason]);

  /** Without an answer, the same request is sent again with the same key. */
  function keyFor(request: string) {
    if (pending.current?.request !== request) pending.current = { request, key: crypto.randomUUID() };
    return pending.current.key;
  }

  function ask(open: boolean) {
    // One question is one restart, however often its request has to be sent.
    if (open) pending.current = undefined;
    setOpen(open);
  }

  async function send(work: () => Promise<void>) {
    setBusy(true);
    try {
      await work();
      pending.current = undefined;
    } catch (error) {
      notify(explain(error), true);
    } finally {
      setBusy(false);
    }
  }

  const restart = () =>
    send(async () => {
      const params = { project: project.id, member: member.id };
      onChange(
        await call("POST /v1/projects/{project}/members/{member}/machine/restart", { params, key: keyFor("restart"), body: { confirm: true } }),
      );
      setOpen(false);
    });

  /** The Manager and its Machine are set up with the project. */
  async function provision(latest: boolean, attempt: number, key: string) {
    const params = { project: project.id, member: member.id };
    if (member.role === "member")
      return call("POST /v1/projects/{project}/members/{member}/provision", { params, key, body: { use_project_setup: latest } });
    const body = { attempt, use_project_setup: latest };
    await call("POST /v1/projects/{project}/provision", { params: { project: project.id }, key, body });
  }

  const retry = () =>
    send(async () => {
      const attempt = project.setup?.attempt ?? 0;
      const key = keyFor("setup " + attempt);
      // Somebody may have corrected the setup script. Core refuses that if the failure came before any script ran.
      const machine = await provision(true, attempt, key).catch((error) => {
        if (error instanceof CallError && error.code === "invalid") return provision(false, attempt, key + "-same");
        throw error;
      });
      onChange(machine || undefined);
    });

  if (away)
    return (
      <div className="chat-problem flex" role="status">
        {machine.reason || `The ${machine.restartable ? "Machine" : "computer"} ${offline(machine)}. You can still send messages.`}
      </div>
    );
  if (machine.state === "restarting")
    return (
      <div className="chat-problem flex" role="status">
        Restarting the Machine…
      </div>
    );
  // With a reason, the setup failed. Without one, it still runs.
  if (machine.state === "starting" && machine.reason)
    return (
      <div className="chat-problem flex">
        <span role="status">{machine.reason}</span>
        {machine.retryable && (
          <button type="button" disabled={busy} onClick={() => void retry()}>
            Try again
          </button>
        )}
      </div>
    );
  if (machine.state !== "not_answering") return null;

  return (
    <div className="chat-problem flex">
      <span role="status">{machine.reason || "The Machine isn’t answering."}</span>
      {machine.restartable && (
        <Dialog.Root open={open} onOpenChange={ask}>
          <Dialog.Trigger asChild>
            <button type="button">Restart</button>
          </Dialog.Trigger>
          <Dialog.Portal>
            <Dialog.Overlay className="ade-scrim">
              <Dialog.Content className="ade-dialog">
                <Dialog.Title>Restart this Machine?</Dialog.Title>
                <Dialog.Description>
                  Commands that are running now end and are not repeated. The files on its disk stay.
                </Dialog.Description>
                <footer className="flex">
                  <Dialog.Close asChild>
                    <Button>Cancel</Button>
                  </Dialog.Close>
                  <Button kind="danger" busy={busy} onClick={() => void restart()}>
                    Restart Machine
                  </Button>
                </footer>
              </Dialog.Content>
            </Dialog.Overlay>
          </Dialog.Portal>
        </Dialog.Root>
      )}
    </div>
  );
}
