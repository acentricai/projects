// Made by `make types` from core/api. Do not edit.

/** AttachMachine binds a Machine to an already enrolled Host. */
export interface AttachMachine {
  host_id: string;
}

export interface AttachedMachine {
  id: string;
}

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

/** Command is a saved snapshot, not an instruction to run anything. */
export interface Command {
  id: string;
  machine_id: string;
  state: string;
  submitted_at: string;
  started_at?: string;
  finished_at?: string;
  stop_requested: boolean;
  setup?: boolean;
  problem?: string;
  result?: CommandResult;
}

export interface CommandFile {
  path: string;
  size: number;
}

export interface CommandResult {
  exit_code: number | null;
  stopped_by: string;
  duration_ms: number;
  bytes: number;
  lines: number;
  tail: string;
  files: CommandFile[];
}

export interface CoreKey {
  public_key: string;
}

/** Error is the body of every response that is not a success. */
export interface Error {
  code: ErrorCode;
  /** For people. Decide by the code. */
  message: string;
}

export type ErrorCode = "invalid" | "denied" | "not_found" | "conflict" | "too_large" | "busy" | "offline" | "unavailable" | "timeout" | "internal";

export interface HostRegistered {
  id: string;
}

/**
 * HostRegistration accepts the record printed by host init. The bind address
 * is not a trusted dial target; only the operator supplies the Boat endpoint.
 */
export interface HostRegistration {
  id: string;
  public_key: string;
  mode: string;
  address?: string;
  endpoint?: string;
}

export interface HostStatus {
  id: string;
  online: boolean;
  ready: boolean;
  generation: number;
  version?: string;
  problem?: string;
}

/** ObjectKind is the kind of an object that screens show. */
export type ObjectKind = "account" | "machine" | "member" | "project";

/**
 * StartCommand executes either a Bash script or a program with literal arguments.
 * Idempotency-Key identifies the request. WaitMS may change across retries.
 */
export interface StartCommand {
  bash?: string;
  program?: string;
  args?: string[];
  cwd?: string;
  env?: Record<string, string>;
  stdin?: string;
  timeout_ms?: number;
  wait_ms?: number;
}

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
