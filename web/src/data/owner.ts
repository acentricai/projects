import { call } from "../api/client.ts";
import type { Owner } from "../api/generated.ts";
import type { Query } from "../api/live.ts";

export type { Owner };

export const owner: Query<Owner> = {
  key: "owner",
  load: (signal) => call("GET /v1/owner", { signal }),
  changedBy: ({ kind }) => kind === "owner",
};
