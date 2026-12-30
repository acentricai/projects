import { useEffect, useState } from "react";
import { onSignedOut } from "../api/client.ts";
import { Live } from "../api/live.ts";
import { deviceKind, session, type Device } from "../api/session.ts";
import { followChanges, followDevices } from "../api/stream.ts";
import { LiveProvider, useLive } from "../api/useLive.ts";
import { ChatState } from "../chat/index.tsx";
import { Setup } from "../start/index.tsx";
import { useLasting } from "../ui/index.ts";
import { Frame } from "./Frame.tsx";

/** Everything a paired browser sees, kept up to date while it is open. */
export function Connected({ device, onExit }: { device: Device; onExit: () => void }) {
  const [live, setLive] = useState<Live>();
  const [down, setDown] = useState(false);
  const away = useLasting(down, 3000); // A restart of Core takes less.

  useEffect(() => {
    const live = new Live(() => !document.hidden);
    live.seed(session, device);
    // A failing stream can mean that this browser was removed.
    const lost = () => live.refresh(session);
    let connected = false;
    const closeChanges = followChanges({
      started: () => {
        setDown(false);
        if (connected) live.refreshAll({ certain: true, match: (q) => q !== session });
        connected = true;
      },
      change: (change) => live.signal(change),
      lost: () => {
        setDown(true);
        lost();
      },
    });
    let devicesConnected = false;
    const closeDevices = followDevices({
      changed: () => {
        if (devicesConnected) live.signal({ kind: deviceKind, id: "" });
        devicesConnected = true;
      },
      signedOut: onExit,
      lost,
    });
    const forget = onSignedOut(onExit);
    const refresh = () => live.refreshAll();
    addEventListener("focus", refresh);
    addEventListener("online", refresh);
    document.addEventListener("visibilitychange", refresh);
    setLive(live);
    return () => {
      closeChanges();
      closeDevices();
      forget();
      removeEventListener("focus", refresh);
      removeEventListener("online", refresh);
      document.removeEventListener("visibilitychange", refresh);
      live.close();
    };
  }, [onExit]);

  if (!live) return null;
  return (
    <LiveProvider value={live}>
      <div className="connection" role="status">
        {away && "Can’t reach your core. Reconnecting…"}
      </div>
      <SameDevice id={device.id} onExit={onExit} />
      <Setup>
        <ChatState>
          <Frame onExit={onExit} />
        </ChatState>
      </Setup>
    </LiveProvider>
  );
}

/** Another tab can sign out and pair again, which makes this browser a new device. */
function SameDevice({ id, onExit }: { id: string; onExit: () => void }) {
  const { value } = useLive(session);
  const changed = !!value && value.id !== id;
  useEffect(() => {
    if (changed) onExit();
  }, [changed, onExit]);
  return null;
}
