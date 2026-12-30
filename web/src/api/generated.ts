// Made by `make types` from core/api. Do not edit.

/**
 * Change says that an object is new, different or gone. The client reads the
 * object to find out which. Numbers only grow. If an object changes several
 * times, a client that was away gets only the last change.
 */
export interface Change {
  number: number;
  kind: ObjectKind;
  id: string;
}

/**
 * ChangesStart is the number from which the stream continues. If it is not the
 * number the client asked for, the client must read everything on screen again.
 */
export interface ChangesStart {
  number: number;
}

/** Error is the body of every response that is not a success. */
export interface Error {
  code: ErrorCode;
  /** For people. Decide by the code. */
  message: string;
}

export type ErrorCode = "invalid" | "denied" | "not_found" | "conflict" | "too_large" | "busy" | "offline" | "unavailable" | "timeout" | "internal";

/** ObjectKind is the kind of an object that screens show. */
export type ObjectKind = "account" | "machine" | "member" | "project";

/** Status says that Core runs, and which one. */
export interface Status {
  version: string;
  started_at: string;
}

/** Every route that a browser may call. */
export interface Routes {
  "GET /v1/changes": { key: false; events: Change };
  "GET /v1/status": { key: false; response: Status };
}
