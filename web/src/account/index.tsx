// The door of web-account: the owner's settings. The frame uses only what this
// file exports. Until that piece lands, it is a placeholder.
import * as Dialog from "@radix-ui/react-dialog";
import { Button } from "../ui/index.ts";

type Props = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  /** Moves the focus back to where the dialog was opened. */
  onCloseFocus: () => void;
  /** Shows the pairing screen after signing out. */
  onExit: () => void;
};

export function AccountSettings({ open, onOpenChange, onCloseFocus }: Props) {
  return (
    <Dialog.Root open={open} onOpenChange={onOpenChange}>
      <Dialog.Portal>
        <Dialog.Overlay className="ade-scrim">
          <Dialog.Content
            className="ade-dialog"
            aria-describedby={undefined}
            onCloseAutoFocus={(event) => {
              event.preventDefault();
              onCloseFocus();
            }}
          >
            <Dialog.Title>Account settings</Dialog.Title>
            <footer className="flex">
              <Button onClick={() => onOpenChange(false)}>Close</Button>
            </footer>
          </Dialog.Content>
        </Dialog.Overlay>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
