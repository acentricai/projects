import * as Dialog from "@radix-ui/react-dialog";
import { useEffect, useRef, useState } from "react";
import { call, explain, request } from "../api/client.ts";
import type { Member, MemberMachine } from "../api/generated.ts";
import type { Project } from "../data/projects.ts";
import { Button, useToast } from "../ui/index.ts";

// The projects and people pieces add these fields and the two routes for a retry.
// Then this file uses call() and the generated types.
type Machine = MemberMachine & { retryable?: boolean };
type WithSetup = Project & { setup?: { attempt: number } };

type Props = {
  project: Project;
  member: Member;
  machine: Machine;
  /** Shows the state that Core answered with, or reads it. */
  onChange: (machine?: MemberMachine) => void;
};

/**
 * Says that the setup of the Machine failed, and starts it again. Or that the Machine
 * hangs, and restarts it after a question. Other states are no fault.
 */
export function MachineNotice({ project, member, machine, onChange }: Props) {
  const notify = useToast();
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const key = useRef("");
  // A lost answer is asked for again with the same key. The next failure is a new request.
  useEffect(() => {
    key.current = "";
  }, [machine.state, !machine.reason]);

  function ask(open: boolean) {
    // One question is one restart, however often its request has to be sent.
    if (open) key.current = crypto.randomUUID();
    setOpen(open);
  }

  async function send(work: () => Promise<void>) {
    setBusy(true);
    try {
      await work();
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
        await call("POST /v1/projects/{project}/members/{member}/machine/restart", { params, key: (key.current ||= crypto.randomUUID()), body: { confirm: true } }),
      );
      setOpen(false);
    });

  const retry = () =>
    send(async () => {
      key.current ||= crypto.randomUUID();
      if (member.role === "manager") {
        const attempt = (project as WithSetup).setup?.attempt ?? 0;
        await request("POST", `/v1/projects/${project.id}/provision`, { key: key.current, body: { attempt, use_project_setup: false } });
        onChange();
      } else onChange(await request<MemberMachine>("POST", `/v1/projects/${project.id}/members/${member.id}/provision`, { key: key.current }));
    });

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
