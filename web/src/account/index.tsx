// The door of web-account: the owner's settings. The frame uses only what this
// file exports. Until that piece lands, it only offers Sign out.
import * as Dialog from "@radix-ui/react-dialog";
import { Button, SettingRow } from "../ui/index.ts";

type Props = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  /** Moves the focus back to where the dialog was opened. */
  onCloseFocus: () => void;
  signingOut: boolean;
  /** Ends the session of this browser and shows the pairing screen. */
  signOut: () => void;
};

export function AccountSettings({ open, onOpenChange, onCloseFocus, signingOut, signOut }: Props) {
  return (
    <Dialog.Root open={open} onOpenChange={onOpenChange}>
      <Dialog.Portal>
        <Dialog.Overlay className="ade-scrim">
          <Dialog.Content
            className="ade-dialog"
            aria-describedby={undefined}
            onOpenAutoFocus={(event) => {
              // Enter must not sign out right after opening.
              event.preventDefault();
              (event.currentTarget as HTMLElement).focus();
            }}
            onCloseAutoFocus={(event) => {
              event.preventDefault();
              onCloseFocus();
            }}
          >
            <Dialog.Title>Account settings</Dialog.Title>
            <SettingRow name="Sign out" description="You’ll need a new pairing key to reconnect this device.">
              <Button className="red" busy={signingOut} onClick={signOut}>
                Sign out
              </Button>
            </SettingRow>
            <footer className="flex">
              <Button onClick={() => onOpenChange(false)}>Close</Button>
            </footer>
          </Dialog.Content>
        </Dialog.Overlay>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
