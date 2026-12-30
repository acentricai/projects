// See projects.ts.
import { request } from "../api/client.ts";
import type { Query } from "../api/live.ts";
import type { AvatarLook } from "../ui/avatar.tsx";

export type Owner = AvatarLook & { name: string };

export const owner: Query<Owner> = {
  key: "owner",
  load: (signal) => request("GET", "/v1/owner", { signal }),
  changedBy: ({ kind }) => kind === "owner",
};
