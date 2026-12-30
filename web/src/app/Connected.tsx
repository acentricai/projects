import { useEffect, useState } from "react";
import type { Live } from "../api/live.ts";
import { session, type Device } from "../api/session.ts";
import { LiveProvider, useLive } from "../api/useLive.ts";
import { ChatState } from "../chat/index.tsx";
import { Setup } from "../start/index.tsx";
import { useLasting } from "../ui/index.ts";
import { connectLive } from "./connect.ts";
import { Frame } from "./Frame.tsx";

/** Everything a paired browser sees, kept up to date while it is open. */
export function Connected({ device, onExit }: { device: Device; onExit: () => void }) {
  const [live, setLive] = useState<Live>();
  const [down, setDown] = useState(false);
  const away = useLasting(down, 3000); // A restart of Core takes less.

  useEffect(() => {
    const { live, close } = connectLive({
      device,
      visible: () => !document.hidden,
      onDown: setDown,
      onExit,
    });
    const refresh = () => live.refreshAll();
    addEventListener("focus", refresh);
    addEventListener("online", refresh);
    document.addEventListener("visibilitychange", refresh);
    setLive(live);
    return () => {
      close();
      removeEventListener("focus", refresh);
      removeEventListener("online", refresh);
      document.removeEventListener("visibilitychange", refresh);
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
