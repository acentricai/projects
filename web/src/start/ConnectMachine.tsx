import * as Dialog from "@radix-ui/react-dialog";
import { Laptop } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { Machines } from "../account/Machines.tsx";
import type { PersonalMachine } from "../api/generated.ts";
import { Button } from "../ui/index.ts";

type Props = { machines: PersonalMachine[]; disabled: boolean; connected: (machine: string) => void };

/** Connects one more of the owner's computers without leaving the draft of the project. */
export function ConnectMachine({ machines, disabled, connected }: Props) {
  const [open, setOpen] = useState(false);
  const known = useRef<string[]>([]);

  // The one that arrives while the command is on screen is the one they want.
  const arrived = open ? machines.find((m) => m.available && !known.current.includes(m.id))?.id : undefined;
  useEffect(() => {
    if (!arrived) return;
    connected(arrived);
    setOpen(false);
  }, [arrived]);

  return (
    <Dialog.Root
      open={open}
      onOpenChange={(next) => {
        known.current = machines.map(({ id }) => id);
        setOpen(next);
      }}
    >
      <Dialog.Trigger asChild>
        <Button className="setup-connect" disabled={disabled}>
          <Laptop aria-hidden="true" />
          Connect a computer
        </Button>
      </Dialog.Trigger>
      <Dialog.Portal>
        <Dialog.Overlay className="ade-scrim">
          <Dialog.Content className="ade-dialog connect-machine" aria-describedby={undefined}>
            <Dialog.Title className="sr-only">Connect a computer</Dialog.Title>
            <Machines />
            <footer className="flex">
              <Dialog.Close asChild>
                <Button>Close</Button>
              </Dialog.Close>
            </footer>
          </Dialog.Content>
        </Dialog.Overlay>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
