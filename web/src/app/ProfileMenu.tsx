import * as Menu from "@radix-ui/react-dropdown-menu";
import { ChevronsUpDown, LogOut, Settings } from "lucide-react";
import { useState, type Ref } from "react";
import { CallError } from "../api/client.ts";
import { logout } from "../api/session.ts";
import { useLive } from "../api/useLive.ts";
import { owner } from "../data/owner.ts";
import { Avatar, useToast } from "../ui/index.ts";

type Props = { ref: Ref<HTMLButtonElement>; openSettings: () => void; onExit: () => void };

/** The owner, their settings and Logout, at the bottom of the sidebar. */
export function ProfileMenu({ ref, openSettings, onExit }: Props) {
  const { value } = useLive(owner);
  const name = value?.name ?? "Profile";
  const notify = useToast();
  const [leaving, setLeaving] = useState(false);

  async function leave() {
    setLeaving(true);
    try {
      await logout();
      onExit();
    } catch (error) {
      if (error instanceof CallError && error.code === "signed_out") return;
      setLeaving(false);
      notify("Couldn’t log out. Try again.", true);
    }
  }

  return (
    <div className="sidebar-footer">
      <hr />
      <div className="sidebar-bar profile-bar">
        <Menu.Root modal={false}>
          <Menu.Trigger className="sidebar-trigger flex" ref={ref} aria-label={"Profile, " + name} disabled={leaving}>
            <Avatar {...value} />
            <span className="sidebar-name grow">{name}</span>
            <ChevronsUpDown aria-hidden="true" />
          </Menu.Trigger>
          <Menu.Portal>
            <Menu.Content className="ade-popup sidebar-menu" side="top" align="start" sideOffset={6} collisionPadding={10}>
              <Menu.Item className="sidebar-item" onSelect={openSettings}>
                <Settings aria-hidden="true" />
                Settings
              </Menu.Item>
              <Menu.Item className="sidebar-item" onSelect={() => void leave()}>
                <LogOut aria-hidden="true" />
                Logout
              </Menu.Item>
            </Menu.Content>
          </Menu.Portal>
        </Menu.Root>
      </div>
    </div>
  );
}
