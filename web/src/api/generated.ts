// Made by `make types` from core/api. Do not edit.

/** Avatar is a gradient or a picture. Exactly one is set. */
export interface Avatar {
  /** 0 to 5. */
  gradient?: number;
  /** The address of a PNG. A new picture has a new address. */
  picture?: string;
}

/** BoatAccount describes the current connection without exposing the key. */
export interface BoatAccount {
  name: string;
  /** disconnected, connected, rejected, or unavailable */
  state: string;
  /** Server supplies the key. It cannot be replaced here. */
  managed: boolean;
  revision: string;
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

/** Choice is the account, model and settings of an agent. */
export interface Choice {
  account: string;
  model: string;
  /** Left out is the default. */
  reasoning?: string;
  /** Left out is false. */
  persistent?: boolean;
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

/**
 * CreateProject makes a project with its Manager. The answer comes before the
 * Machine is ready.
 *
 * "denied" means that a model is not allowed or not offered any more, "busy" that
 * the Machine is in use. "conflict" means that the key was used for something else.
 * For the key "first-project", the project then exists already.
 */
export interface CreateProject {
  /** Up to 256 bytes. */
  name: string;
  /** Left out is any gradient. */
  avatar?: NewAvatar;
  grants: Grants;
  manager: Choice;
  /**
   * The Manager's Machine: the size of a new sandbox, or an own Machine of the
   * owner that is free.
   */
  size?: string;
  machine?: string;
}

/** DeleteProject repeats the current name, so that nobody deletes the wrong one. */
export interface DeleteProject {
  name: string;
}

/**
 * EditBoat connects a key for the first time or replaces one on the same account.
 * Send the revision from GET even for a first connection. On conflict read again.
 */
export interface EditBoat {
  key: string;
  revision: string;
}

/**
 * EditOwner changes what is set. Revision is the one that the person saw. If it is
 * not the current one, nothing changes, and Error.Current is the Owner.
 */
export interface EditOwner {
  revision: number;
  /** Up to 100 characters. */
  name?: string;
  avatar?: NewAvatar;
}

/**
 * EditProject changes what is set. Revision is the one that the person saw. If it is
 * not the current one, nothing changes, and Error.Current is the Project.
 */
export interface EditProject {
  revision: number;
  name?: string;
  timezone?: string;
  avatar?: NewAvatar;
}

/** Error is the body of every response that is not a success. */
export interface Error {
  code: ErrorCode;
  /** For people. Decide by the code. */
  message: string;
  /**
   * Only with "conflict", when an edit named an old revision: the object as it is
   * now, in the form that the route answers with after a success.
   */
  current?: unknown;
}

export type ErrorCode = "invalid" | "denied" | "not_found" | "conflict" | "too_large" | "busy" | "offline" | "unavailable" | "timeout" | "internal";

/**
 * Grants are the models that a project may use, by account and model ID. What is
 * left out is not allowed.
 */
export type Grants = Record<string, Record<string, ModelGrant>>;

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

export interface JoinMachineNetwork {
  network_id: string;
}

export interface MachineNetwork {
  network_id: string;
  hostname: string;
}

export interface MachinePower {
  state: string;
  sleep_at?: string;
  data_expires_at?: string;
}

export interface MachineSetup {
  state: string;
  attempt: number;
  command_id?: string;
  exit_code?: number;
  reason?: string;
}

/** MachineStatus is passive: it never wakes compute to answer a status request. */
export interface MachineStatus {
  id: string;
  state: string;
  created: string;
  provider: string;
  environment_id?: string;
  host_id?: string;
  ready: boolean;
  online: boolean;
  active_holds: number;
  power_problem: boolean;
  size?: string;
  install_version?: string;
  capabilities: string[];
  setup?: MachineSetup;
  problem?: string;
}

/** ModelGrant allows a model, except for some settings. */
export interface ModelGrant {
  disabled_reasoning?: string[];
  disable_persistent?: boolean;
}

/** NewAvatar has either a gradient or a picture. */
export interface NewAvatar {
  /** 0 to 5. */
  gradient?: number;
  /** A PNG of 256×256 pixels and up to 320 KiB. */
  picture?: string;
}

/** ObjectKind is the kind of an object that screens show. */
export type ObjectKind = "account" | "github" | "machine" | "member" | "owner" | "project";

/** Owner is the person this Core belongs to. */
export interface Owner {
  /** Empty until setup is finished. */
  name: string;
  avatar: Avatar;
  /** Goes up with every edit. */
  revision: number;
}

export interface Project {
  id: string;
  name: string;
  /** Such as "Europe/Berlin". Never empty. */
  timezone: string;
  avatar: Avatar;
  /** Goes up with every edit. */
  revision: number;
}

export interface RetryMachineSetup {
  attempt: number;
  use_project_setup: boolean;
}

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
  "GET /v1/boat": { key: false; response: BoatAccount };
  "PUT /v1/boat": { key: false; request: EditBoat; response: BoatAccount };
  "GET /v1/changes": { key: false; events: Change };
  "GET /v1/owner/avatar/{version}": { key: false };
  "GET /v1/owner": { key: false; response: Owner };
  "PATCH /v1/owner": { key: false; request: EditOwner; response: Owner };
  "GET /v1/projects/{project}/avatar/{version}": { key: false };
  "DELETE /v1/projects/{project}": { key: false; request: DeleteProject };
  "PATCH /v1/projects/{project}": { key: false; request: EditProject; response: Project };
  "GET /v1/projects": { key: false; response: Project[] };
  "POST /v1/projects": { key: true; request: CreateProject; response: Project };
  "GET /v1/status": { key: false; response: Status };
}
