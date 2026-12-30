import { onSignedOut } from "../api/client.ts";
import { Live } from "../api/live.ts";
import { deviceKind, session, type Device } from "../api/session.ts";
import { followChanges, followDevices, type Connect } from "../api/stream.ts";

/**
 * Connects a Live store to Core's change stream and Gateway's device stream.
 * On the first handshake, reads that began before the stream opened are
 * reconciled against the stream's head cursor so changes in that gap are never
 * lost, while reads already at or past head are not duplicated.
 */
export function connectLive({
  device,
  visible,
  onDown,
  onExit,
  changes,
  devices,
}: {
  device: Device;
  visible: () => boolean;
  onDown: (down: boolean) => void;
  onExit: () => void;
  changes?: Connect;
  devices?: Connect;
}) {
  const live = new Live(visible);
  live.seed(session, device);
  // A failing stream can mean that this browser was removed.
  const lost = () => live.refresh(session);
  let connected = false;
  const closeChanges = followChanges(
    {
      started: (head) => {
        onDown(false);
        if (connected) {
          live.refreshAll({ certain: true, match: (q) => q !== session });
        } else {
          // Member phase hints are unnumbered, so any member query already
          // subscribed before the first handshake rereads once.
          live.reconcile(head, {
            match: (q) => q !== session,
            mustRefresh: (q) => q.changedBy({ kind: "member", id: "" }),
          });
        }
        connected = true;
      },
      change: (change) => live.signal(change),
      lost: () => {
        onDown(true);
        lost();
      },
    },
    changes,
  );
  let devicesConnected = false;
  const closeDevices = followDevices(
    {
      changed: (seenId) => {
        if (seenId && seenId !== device.id) {
          onExit();
          return;
        }
        if (devicesConnected || !seenId) {
          live.signal({ kind: deviceKind, id: "" });
        } else {
          // The stream proved this browser still holds the same device, so
          // session does not need a duplicate read; reconcile any other device query.
          live.refreshAll({
            certain: true,
            match: (q) => q !== session && q.changedBy({ kind: deviceKind, id: "" }),
          });
        }
        devicesConnected = true;
      },
      signedOut: onExit,
      lost,
    },
    devices,
  );
  const forget = onSignedOut(onExit);
  const close = () => {
    closeChanges();
    closeDevices();
    forget();
    live.close();
  };
  return { live, close };
}
