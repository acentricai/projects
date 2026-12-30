import { call } from "../api/client.ts";
import type { EditOwner } from "../api/generated.ts";
import { useLive, useLiveStore } from "../api/useLive.ts";
import { owner } from "../data/owner.ts";
import { useEdits } from "../data/use-edits.ts";
import { Avatar, AvatarPicker, Button, NameField, SettingRow } from "../ui/index.ts";
import { Devices } from "./Devices.tsx";
import { ThemePicker } from "./ThemePicker.tsx";

/** The profile, the look of this browser, the paired devices and signing out. */
export function General({ signingOut, signOut }: { signingOut: boolean; signOut: () => void }) {
  const live = useLiveStore();
  const { value } = useLive(owner);
  const { save, settled } = useEdits(value, (next) => live.edit(owner, () => next));
  const edit = (message: string, change: Omit<EditOwner, "revision">) =>
    save(message, ({ revision }) => call("PATCH /v1/owner", { body: { revision, ...change } }));

  return (
    <>
      <section aria-labelledby="general-heading">
        <h2 id="general-heading">General</h2>
        <div className="settings-card">
          {value && (
            <>
              <SettingRow name="Profile avatar" description="Shown in the sidebar.">
                <AvatarPicker label="Profile" avatar={value.avatar} save={(avatar) => edit("Profile avatar updated", { avatar })}>
                  <Avatar {...value.avatar} />
                </AvatarPicker>
              </SettingRow>
              <SettingRow name="Display name" htmlFor="owner-name">
                <NameField
                  owner
                  id="owner-name"
                  name={value.name}
                  missing="Enter a display name."
                  onSave={(name) => edit("Display name updated", { name })}
                />
              </SettingRow>
            </>
          )}
          <ThemePicker />
        </div>
      </section>
      <Devices />
      <section aria-labelledby="signout-heading" className="danger-zone">
        <h2 id="signout-heading">Danger zone</h2>
        <div className="settings-card">
          <SettingRow name="Sign out" description="You’ll need a new pairing key to reconnect this device.">
            <Button
              id="owner-logout"
              className="danger-button"
              busy={signingOut}
              onClick={() => void settled().then(signOut)}
            >
              Sign out
            </Button>
          </SettingRow>
        </div>
      </section>
    </>
  );
}
