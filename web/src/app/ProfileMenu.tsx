import * as Menu from "@radix-ui/react-dropdown-menu";
import { ChevronsUpDown, LogOut, Settings } from "lucide-react";
import type { Ref } from "react";
import { useLive } from "../api/useLive.ts";
import { owner } from "../data/owner.ts";
import { Avatar } from "../ui/index.ts";

type Props = { ref: Ref<HTMLButtonElement>; openSettings: () => void; leaving: boolean; leave: () => void };

/** The owner, their settings and Logout, at the bottom of the sidebar. */
export function ProfileMenu({ ref, openSettings, leaving, leave }: Props) {
  const { value } = useLive(owner);
  const name = value?.name || "Profile";

  return (
    <div className="sidebar-footer">
      <hr />
      <div className="sidebar-bar profile-bar">
        <Menu.Root modal={false}>
          <Menu.Trigger className="sidebar-trigger flex" ref={ref} aria-label={"Profile, " + name} disabled={leaving}>
            <Avatar {...value?.avatar} />
            <span className="sidebar-name grow">{name}</span>
            <ChevronsUpDown aria-hidden="true" />
          </Menu.Trigger>
          <Menu.Portal>
            <Menu.Content className="ade-popup sidebar-menu" side="top" align="start" sideOffset={6} collisionPadding={10}>
              <Menu.Item className="sidebar-item" onSelect={openSettings}>
                <Settings aria-hidden="true" />
                Settings
              </Menu.Item>
              <Menu.Item className="sidebar-item" onSelect={leave}>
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
