import * as Dialog from "@radix-ui/react-dialog";
import { useRef, useState } from "react";
import { call, explain } from "../api/client.ts";
import type { MemberMachine } from "../api/generated.ts";
import { Button, useToast } from "../ui/index.ts";

type Props = {
  project: string;
  member: string;
  machine: MemberMachine;
  /** Shows the state that Core answered with. */
  onChange: (machine: MemberMachine) => void;
};

/**
 * Says that the setup of the Machine failed, or that it hangs, and then restarts it
 * after a question. Other states are no fault.
 */
export function MachineNotice({ project, member, machine, onChange }: Props) {
  const notify = useToast();
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const key = useRef("");

  if (machine.state === "restarting")
    return (
      <div className="chat-problem flex" role="status">
        Restarting the Machine…
      </div>
    );
  // With a reason, the setup failed. Without one, it still runs.
  if (machine.state === "starting" && machine.reason)
    return (
      <div className="chat-problem flex" role="status">
        {machine.reason}
      </div>
    );
  if (machine.state !== "not_answering") return null;

  function ask(open: boolean) {
    // One question is one restart, however often its request has to be sent.
    if (open) key.current = crypto.randomUUID();
    setOpen(open);
  }

  async function restart() {
    setBusy(true);
    try {
      const params = { project, member };
      onChange(
        await call("POST /v1/projects/{project}/members/{member}/machine/restart", { params, key: key.current, body: { confirm: true } }),
      );
      setOpen(false);
    } catch (error) {
      notify(explain(error), true);
    } finally {
      setBusy(false);
    }
  }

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
