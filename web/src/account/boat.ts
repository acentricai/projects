import { call, CallError } from "../api/client.ts";

/** Connects the first key for Boat, or a new one for the same account. */
export async function saveBoatKey(key: string) {
  const { revision } = await call("GET /v1/boat", {});
  try {
    return await call("PUT /v1/boat", { body: { key, revision } });
  } catch (error) {
    if (error instanceof CallError && error.code === "denied")
      throw new CallError("denied", "Boat didn’t accept that key. Check it and try again.");
    throw error;
  }
}
