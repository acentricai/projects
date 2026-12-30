// Gateway keeps the paired browsers. Core does not know them.
import { request } from "../api/client.ts";
import type { Query } from "../api/live.ts";
import { deviceKind, type Device } from "../api/session.ts";

export type DeviceList = {
  devices: Device[];
  /** This browser. */
  current: string;
  /** The unused key that this browser made last. */
  pending?: string;
  pending_expires_at?: number;
};
/** Only the answer to createKey has the key itself. */
export type Invitation = { id: string; key: string; link: string; expires_at: number };

export const deviceList: Query<DeviceList> = {
  key: "devices",
  load: (signal) => request("GET", "/api/devices", { signal }),
  changedBy: ({ kind }) => kind === deviceKind,
};
export const removeDevice = (id: string) => request<void>("DELETE", "/api/devices/" + id);
export const createKey = () => request<Invitation>("POST", "/api/pairing-keys");
export const cancelKey = (id: string) => request<void>("DELETE", "/api/pairing-keys/" + id);
