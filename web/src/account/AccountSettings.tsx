import * as Dialog from "@radix-ui/react-dialog";
import { X } from "lucide-react";
import { useLayoutEffect, useRef, useState } from "react";
import { Button } from "../ui/index.ts";
import { General } from "./General.tsx";
import { GitHub } from "./GitHub.tsx";
import { Machines } from "./Machines.tsx";
import { Navigation, type Page } from "./Navigation.tsx";
import { ProviderAccounts } from "./ProviderAccounts.tsx";
import { Sandboxes } from "./Sandboxes.tsx";
import "../ui/settings.css";
import "./account.css";

type Props = {
  open: boolean;
  /** The page it opens with. */
  first: Page;
  onOpenChange: (open: boolean) => void;
  /** Moves the focus back to where the dialog was opened. */
  onCloseFocus: () => void;
  signingOut: boolean;
  /** Ends the session of this browser and shows the pairing screen. */
  signOut: () => void;
};

const contents = { accounts: ProviderAccounts, sandboxes: Sandboxes, machines: Machines, github: GitHub };
const inToast = (target: EventTarget | null) => !!(target as Element | null)?.closest(".ade-toasts");

/** The owner's settings, in a window above the current screen. */
export function AccountSettings({ open, first, onOpenChange, onCloseFocus, signingOut, signOut }: Props) {
  const [page, setPage] = useState(first);
  /** After a click, a focus ring on the profile would only distract. */
  const pointerClose = useRef(false);
  const Content = page === "general" ? undefined : contents[page];

  useLayoutEffect(() => {
    if (open) setPage(first);
  }, [open, first]);

  function change(next: boolean) {
    // Closing saves the field that is being edited.
    const active = document.activeElement;
    if (!next && active instanceof HTMLInputElement && active.matches("[data-dirty]")) active.blur();
    onOpenChange(next);
  }

  return (
    <Dialog.Root open={open} onOpenChange={change}>
      <Dialog.Portal>
        <Dialog.Overlay className="ade-scrim account-layer" />
        <Dialog.Content
          className="ade-dialog account-window"
          aria-describedby={undefined}
          onOpenAutoFocus={(event) => {
            pointerClose.current = false;
            event.preventDefault();
            (event.currentTarget as HTMLElement).focus();
          }}
          onCloseAutoFocus={(event) => {
            event.preventDefault();
            if (!pointerClose.current) onCloseFocus();
          }}
          onPointerDownOutside={(event) => {
            pointerClose.current = !inToast(event.target);
          }}
          onInteractOutside={(event) => {
            if (inToast(event.target)) event.preventDefault();
          }}
          onEscapeKeyDown={(event) => {
            // The first Escape discards what is typed.
            const active = document.activeElement;
            const searching = active instanceof HTMLInputElement && active.id === "account-search" && active.value;
            if (active?.matches("[data-dirty]") || searching) event.preventDefault();
          }}
          onKeyDown={(event) => {
            const { key, ctrlKey, metaKey, altKey, target } = event;
            if (key !== "/" || ctrlKey || metaKey || altKey || target instanceof HTMLInputElement) return;
            event.preventDefault();
            document.getElementById("account-search")?.focus();
          }}
        >
          <Navigation page={page} select={setPage} />
          <Dialog.Close asChild>
            <Button
              className="account-close"
              size="icon"
              kind="ghost"
              aria-label="Close settings"
              onClick={(event) => {
                pointerClose.current = event.detail > 0;
              }}
            >
              <X aria-hidden="true" />
            </Button>
          </Dialog.Close>
          <div className="account-scroll" key={page}>
            <div className="settings-page account-page" id="account-page" tabIndex={-1}>
              <Dialog.Title asChild>
                <h1>Account settings</h1>
              </Dialog.Title>
              {Content ? <Content /> : <General signingOut={signingOut} signOut={signOut} />}
            </div>
          </div>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
