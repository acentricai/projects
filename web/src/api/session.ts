import { request } from "./client.ts";
import type { Query } from "./live.ts";

/** A paired browser. */
export type Device = { id: string; name: string; last_used_at: number };

/** Gateway announces pairing and removal of browsers with this kind. */
export const deviceKind = "device";

export const readSession = (signal?: AbortSignal) => request<Device>("GET", "/api/session", { signal });
/** The key is without its "pk_". */
export const pair = (key: string, name: string) =>
  request<Device>("POST", "/api/pair", { body: { key: "pk_" + key, name } });
export const logout = () => request<void>("DELETE", "/api/session");

export const session: Query<Device> = {
  key: "session",
  load: readSession,
  changedBy: ({ kind }) => kind === deviceKind,
};
