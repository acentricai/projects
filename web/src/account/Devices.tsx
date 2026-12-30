import { Link, Monitor, Plus } from "lucide-react";
import { useEffect, useState } from "react";
import { useLive, useLiveStore } from "../api/useLive.ts";
import { Button, useToast } from "../ui/index.ts";
import { cancelKey, createKey, deviceList, removeDevice, type Invitation } from "./devices.ts";
import { clock, Secret } from "./Secret.tsx";
import { useAction } from "./use-action.ts";

const failure = { unreachable: "Couldn’t update devices. Try again.", timeout: "Couldn’t update devices. Try again." };

/** The browsers that are paired, and a key to pair one more. */
export function Devices() {
  const live = useLiveStore();
  const notify = useToast();
  const { value, error } = useLive(deviceList);
  const { busy, run } = useAction(deviceList);
  /** The key itself is only here. A reload loses it, and it can be replaced. */
  const [made, setMade] = useState<Invitation>();
  const [confirming, setConfirming] = useState<string>();
  const { current, pending, pending_expires_at: expires } = value ?? {};
  const invitation = made && made.id === pending ? made : undefined;

  // Gateway decides when the key expires, even if the clock here is wrong.
  useEffect(() => {
    if (!expires) return;
    const timer = setTimeout(() => live.refresh(deviceList), Math.max(0, expires - Date.now()) + 1000);
    return () => clearTimeout(timer);
  }, [expires]);

  async function remove(id: string) {
    if (!(await run(() => removeDevice(id), failure))) return;
    setConfirming(undefined);
    notify("Device disconnected");
  }

  // This browser comes first, even if another one was paired later.
  const devices = value && [...value.devices].sort((a, b) => Number(b.id === current) - Number(a.id === current));
  return (
    <section aria-labelledby="devices-heading">
      <div className="flex between">
        <h2 id="devices-heading">Connected devices</h2>
        {!invitation && (
          <Button
            id="pair-device"
            disabled={!value || busy}
            onClick={() => void run(async () => setMade(await createKey()), failure)}
          >
            <Plus aria-hidden="true" />
            {pending ? "Replace key" : "Pair device"}
          </Button>
        )}
      </div>
      <div className="settings-card">
        {!devices ? (
          <div className="settings-row muted" role="status">
            {error ? "Couldn’t load devices." : "Loading devices…"}
          </div>
        ) : (
          <>
            {pending && expires && (
              <Secret
                key={pending + !!invitation}
                title="Pairing key"
                description={
                  (invitation
                    ? "Use once on a trusted device to grant full access."
                    : "A key is active. Replace it if you need a new copy.") + ` Expires at ${clock(expires)}.`
                }
                cancelLabel="Cancel key"
                busy={busy}
                cancel={() =>
                  void run(() => cancelKey(pending), failure).then((done) => done && notify("Pairing key cancelled"))
                }
                secret={
                  invitation && {
                    name: "key",
                    value: invitation.key,
                    hidden: "••••••••••••••••",
                    copies: [
                      { name: "pairing key", value: invitation.key },
                      { name: "pairing link", value: invitation.link, icon: <Link aria-hidden="true" /> },
                    ],
                  }
                }
              />
            )}
            {devices.map((device) => (
              <div key={device.id} className="settings-row device-row">
                <div className="flex grow">
                  <Monitor className="muted" aria-hidden="true" />
                  <div className="setting-label grow">
                    <span>{device.name}</span>
                    <p>
                      {device.id === current
                        ? "This device"
                        : confirming === device.id
                          ? "Disconnect this device?"
                          : "Last active " +
                            new Date(device.last_used_at).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" })}
                    </p>
                  </div>
                </div>
                {device.id !== current && (
                  <div className="flex">
                    {confirming === device.id && (
                      <Button kind="ghost" disabled={busy} onClick={() => setConfirming(undefined)}>
                        Cancel
                      </Button>
                    )}
                    <Button
                      className={confirming === device.id ? "red" : undefined}
                      disabled={busy}
                      onClick={() => (confirming === device.id ? void remove(device.id) : setConfirming(device.id))}
                    >
                      Disconnect
                    </Button>
                  </div>
                )}
              </div>
            ))}
          </>
        )}
      </div>
    </section>
  );
}
