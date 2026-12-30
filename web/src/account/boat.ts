import { call } from "../api/client.ts";
import type { BoatAccount } from "../api/generated.ts";
import type { Query } from "../api/live.ts";

/** Reading it makes Core ask Boat whether the key still works. */
export const boatAccount: Query<BoatAccount> = {
  key: "boat",
  load: (signal) => call("GET /v1/boat", { signal }),
  changedBy: () => false,
};

/** Connects the first key, or a new one for the same account. seen is what the person decided on. */
export async function saveBoatKey(key: string, seen?: BoatAccount) {
  const { revision } = seen ?? (await call("GET /v1/boat", {}));
  return call("PUT /v1/boat", { body: { key, revision } });
}
export const rejectedKey = "Boat didn’t accept that key. Check it and try again.";
