// Made by `make types` from core/api. Do not edit.

/** AbandonTurn names the turn that the person saw, so that it never means a later one. */
export interface AbandonTurn {
  turn: string;
}

export interface Account {
  id: string;
  name: string;
  provider: AccountProvider;
  state: AccountState;
  email?: string;
  plan?: string;
  workspace?: string;
  problem?: string;
  /** See SetCompaction. */
  compaction: number;
  /** Changes with name or compaction, not observations. */
  revision: number;
}

export interface AccountCode {
  code: string;
}

export type AccountFlow = "browser" | "device_code" | "code";

/** AccountGrants maps model IDs to their allowed settings on one account. */
export type AccountGrants = Record<string, ModelGrant>;

/** AccountLogin disappears on success or cancellation. Only code flow takes input. */
export interface AccountLogin {
  id: string;
  provider: AccountProvider;
  account?: string;
  flow: AccountFlow;
  status: AccountLoginStatus;
  url?: string;
  user_code?: string;
  expires_at?: string;
  /** invalid_code (try again), expired, runtime_unavailable or sign_in_failed. */
  problem?: string;
}

export type AccountLoginStatus = "starting" | "waiting" | "checking" | "failed";

export type AccountProvider = "codex" | "claude" | "antigravity";

/**
 * AccountSettings lists accounts oldest first, without contacting any provider.
 * GET one account to check its current identity and plan.
 */
export interface AccountSettings {
  accounts: Account[];
  /** Only for the client that started it. */
  login?: AccountLogin;
}

/** AccountSignIn starts an attempt. Read GET /v1/accounts on account changes for progress. */
export interface AccountSignIn {
  provider: AccountProvider;
  /** Reconnect a signed-out account instead of creating one. */
  account?: string;
  /** Defaults to device_code for Codex, code for the others. */
  flow?: AccountFlow;
}

export type AccountState = "connected" | "signed_out" | "unverified" | "identity_mismatch";

/**
 * Activity is what a member and its subagents do and have just done. Texts have up
 * to 240 characters. The transcript has all of it.
 */
export interface Activity {
  /** In the order it started. */
  current: Work[];
  /** The oldest first. */
  recent: Glance[];
}

/** AttachMachine binds a Machine to an already enrolled Host. */
export interface AttachMachine {
  host_id: string;
}

export interface AttachedMachine {
  id: string;
}

/**
 * Attachment is a file or directory in a message. One that no message has used
 * disappears after 24 hours.
 */
export interface Attachment {
  id: string;
  name: string;
  kind: AttachmentKind;
  /** Bytes. Of the tar file, for a directory. */
  size: number;
}

export type AttachmentKind = "file" | "directory";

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
 *
 * What is not stored, such as the phase of a member, changes without a new number: the
 * last one is repeated. A client that was away does not get these changes later.
 */
export interface Change {
  number: number;
  kind: ObjectKind;
  id: string;
}

/** ChangeChoice applies to this message and everything after it. */
export interface ChangeChoice {
  /** What the person saw: Member.Choice. */
  before: Choice;
  next: Choice;
}

/**
 * ChangesStart is the number from which the stream continues. If it is not the
 * number the client asked for, the client must read everything on screen again.
 */
export interface ChangesStart {
  number: number;
}

/** CheckPreview asks whether something listens on a port. */
export interface CheckPreview {
  port: number;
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

/**
 * Conversation is one page of what the owner and a member wrote to each other, and
 * the member at the same moment. What an agent thinks or does is not part of it.
 *
 * Every new message and every change of the member is a Change of the member.
 */
export interface Conversation {
  member: Member;
  /** The oldest first. Up to 50, fewer if they are long. */
  messages: Message[];
  /** With "after" there are later ones, otherwise earlier ones. */
  more: boolean;
}

export interface CoreKey {
  public_key: string;
}

export interface CreateAccount {
  provider: AccountProvider;
  name: string;
}

/**
 * CreateMember starts a member with its first message. Its name is the beginning of
 * that message. The answer comes before its Machine is ready.
 *
 * "denied" means that the choice is not allowed or not offered any more, "invalid"
 * also that an attachment has expired or was sent already, and "busy" that the
 * project itself is still being set up.
 */
export interface CreateMember {
  /** Up to 2 MiB. */
  content: string;
  /** Up to 256. */
  attachments?: string[];
  choice: Choice;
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

export interface CreateResource {
  /** Lowercase letter, then lowercase letters, digits or hyphens. Up to 64 bytes. */
  name: string;
  /** Up to 4096 bytes. */
  description?: string;
  /** HTTPS or loopback HTTP. Up to 4096 bytes. */
  url: string;
  /** Write only. Up to 8192 bytes. */
  bearer_token?: string;
  /** Neither right by default. Settings grants both. */
  manager?: ResourceRights;
}

export interface CreditBalance {
  has_credits: boolean;
  unlimited: boolean;
  balance?: string;
}

/**
 * DeleteProject repeats the exact name. A mismatch is invalid. All members,
 * including the Manager, are archived before removal. A conflict leaves the
 * project intact but archived; the owner can retry or send a direct message.
 */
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

export interface EditMachineDefaults {
  revision: number;
  size?: string;
  /** Up to 1 MiB. Empty clears the script. */
  script?: string;
}

/**
 * EditMember changes what it has. A new account is for the subagents too. Revision is
 * the one that the person saw. If it is not the current one, nothing changes, and
 * Error.Current is the Member.
 */
export interface EditMember {
  revision: number;
  name?: string;
  choice?: Choice;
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
  /** Empty means UTC. An unknown one is "invalid". */
  timezone?: string;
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

/**
 * EditProjectGrants replaces one account's rules. Pass both maps, even when
 * empty. On conflict read Error.Current. If it asks for confirmation, the
 * owner may repeat the edit with Confirmed set to that Manager choice.
 */
export interface EditProjectGrants {
  before: AccountGrants;
  grants: AccountGrants;
  confirmed?: Choice;
}

/**
 * EditResource changes only the supplied fields. Changing the URL of a
 * credentialed resource requires replacing or explicitly clearing its token.
 */
export interface EditResource {
  revision: number;
  name?: string;
  description?: string;
  url?: string;
  /** Omit to keep the token, empty to clear it. */
  bearer_token?: string;
}

/**
 * EditTemplate always uses the revision last seen. An update saves only
 * the draft. Build and clear return before the remote work is complete.
 */
export interface EditTemplate {
  revision: number;
  /** update, build or clear */
  action: string;
  /** Required only for update. Up to 1 MiB; empty is valid. */
  script?: string;
}

/**
 * Entry belongs to one turn, including turns that rolled back. Use its
 * position as ?after= to read the next page.
 */
export interface Entry {
  /** Grows across all agents, with gaps. */
  position: number;
  at: string;
  run: string;
  provider: string;
  /** Of the provider. */
  session: string;
  /** Of the turn, not the one saved now. */
  choice: Choice;
  /** active, uncertain, committed, adopted or rolled_back */
  outcome: string;
  /** The sequence of the last message of the turn, once known. */
  final?: number;
  /** Its sequence counts within the turn. */
  event: unknown;
  /** The inputs that a user or steer message was made of. */
  origins?: unknown;
  /** After this event the provider summarized what came before. */
  compaction?: boolean;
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

export interface GitHubAccount {
  id: string;
  name: string;
  /** If false, ask the owner to reconnect. */
  connected: boolean;
  /** API path to the saved avatar. */
  picture?: string;
}

export interface GitHubLogin {
  id: string;
  account?: string;
  status: GitHubLoginStatus;
  url?: string;
  user_code?: string;
  expires_at?: string;
  /** declined, expired, wrong_github or sign_in_failed. */
  problem?: string;
}

/** GitHubLoginStatus disappears with the login after success or cancellation. */
export type GitHubLoginStatus = "starting" | "waiting" | "failed";

/**
 * GitHubSettings lists accounts in connection order. Commands use the first
 * connected one. To disconnect an account, pass ?next= with the ID of the
 * first connected account that would remain.
 */
export interface GitHubSettings {
  accounts: GitHubAccount[];
  access_url: string;
  /** Only for the client that started it. */
  login?: GitHubLogin;
}

export interface GitHubSignIn {
  /** For reconnect only. */
  account?: string;
}

/** Glance is an entry of a transcript in short. */
export interface Glance {
  position: number;
  at: string;
  agent: string;
  kind: string;
  /** Of the turn, see Entry. */
  outcome: string;
  text?: string;
  tool?: string;
  failed?: boolean;
}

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

/** Keep spending controls attached to their pool, even without a measured window. */
export interface LimitPool {
  id: string;
  name?: string;
  spend_control_reached?: boolean;
  reached_type?: string;
  credits?: CreditBalance;
  individual_limit?: SpendLimit;
}

export interface LimitWindow {
  id: string;
  kind: string;
  label: string;
  group?: string;
  pool_id?: string;
  model_prefixes?: string[];
  models?: string[];
  window_minutes?: number;
  used_percent: number;
  remaining_percent: number;
  exhausted: boolean;
  resets_at?: string;
  needs_refresh?: boolean;
}

/**
 * Limits is a point-in-time observation. An absent control is unknown.
 * A full window alone says nothing about other pools or paid overage.
 */
export interface Limits {
  account: string;
  provider: string;
  plan?: string;
  checked_at: string;
  unavailable?: string;
  ordinary_usage_allowed?: boolean;
  extra_usage_enabled?: boolean;
  zero_spend_cap?: boolean;
  pools?: LimitPool[];
  windows: LimitWindow[];
}

/** MachineDefaults apply only to new sandboxes, not existing reservations. */
export interface MachineDefaults {
  revision: number;
  /** small, default, large or xlarge. */
  size: string;
  /** Bash. Empty means no project setup. */
  script: string;
}

/**
 * MachineLink reserves the ID of a personal Machine. Treat the command
 * as a secret. Issuing another link replaces this client's previous one.
 */
export interface MachineLink {
  id: string;
  command: string;
  expires_at: string;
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

export type MachineState = "starting" | "ready" | "offline" | "not_answering" | "restarting" | "updating" | "update_needed";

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

export interface MachineTerminal {
  id: string;
  attached: boolean;
  cwd: string;
  cols: number;
  rows: number;
  started_at: string;
}

/**
 * MarkRead says that the owner has seen the messages up to one from the member. It
 * is the same for all devices and never goes back. Any other number is "invalid".
 */
export interface MarkRead {
  number: number;
}

/**
 * Member is a Member or the Manager of a project. The Manager has an ID of its own
 * too, see Project.Manager, and is used in the same routes.
 */
export interface Member {
  id: string;
  role: MemberRole;
  name: string;
  archived: boolean;
  /** For the next turn. */
  choice: Choice;
  /** Of the name and the choice, see EditMember. */
  revision: number;
  /** A turn runs, or something waits to start one. */
  busy: boolean;
  /** Left out if nothing keeps it from working. */
  stop?: Stop;
  /** What it does right now, and since when. Left out if it does nothing. */
  phase?: Phase;
  phase_since?: string;
  /** Turns that keep the member or a subagent from working until somebody acts. */
  stuck?: StuckTurn[];
  /** How its Machine is. A member can think and answer while it is not ready. */
  machine: MemberMachine;
  /** Message.Number of the newest unread message to the owner. 0 if there is none. */
  unread: number;
}

/**
 * MemberMachine describes availability, not project setup or agent activity.
 * A sleeping sandbox can be offline without a fault.
 */
export interface MemberMachine {
  state: MachineState;
  /** First observed transition; absent if its time is unknown. */
  since?: string;
  /** Offline sandbox with no work or known fault. Wakes on use. */
  idle?: boolean;
  /** Safe for display, including the last failed restart. */
  reason?: string;
  /** Only for managed Boat sandboxes. */
  restartable: boolean;
  /** Setting it up has failed, and can be tried again. */
  retryable: boolean;
}

export type MemberRole = "manager" | "member";

export interface MemberUsage {
  total: Usage;
  shares: UsageShare[];
}

export interface Message {
  id: string;
  /** Puts messages in order. Later ones have higher numbers. */
  number: number;
  from: Sender;
  /** Markdown, if it is from the member. */
  content: string;
  sent_at: string;
  reply?: Reply;
  attachments: Attachment[];
}

export interface MissingUsage {
  input: number;
  cached: number;
  writes: number;
  output: number;
}

/**
 * Model uses the concrete ID, not an alias. Under /projects/{project},
 * accounts, models and settings are limited to what that project may use.
 * If controls are unknown, GET the individual model to probe them.
 */
export interface Model {
  id: string;
  aliases?: string[];
  name: string;
  description?: string;
  is_default: boolean;
  /** null: unknown; []: no levels. */
  reasoning: string[] | null;
  default_reasoning?: string;
  /** Must choose a level or Persistent. */
  requires_reasoning: boolean;
  /** null: unknown. */
  persistent: boolean | null;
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

/**
 * OpenMachineTerminal starts a terminal, or connects to one that is running. With an
 * ID, nothing else may be set. Without a size, a new one has 80 by 24.
 */
export interface OpenMachineTerminal {
  id?: string;
  /** Runs with bash -c. Left out is the login shell. */
  command?: string;
  cwd?: string;
  env?: Record<string, string>;
  cols?: number;
  rows?: number;
}

/** Owner is the person this Core belongs to. */
export interface Owner {
  /** Empty until setup is finished. */
  name: string;
  avatar: Avatar;
  /** Such as "Europe/Berlin", or "UTC" until it is set. New projects start with it. */
  timezone: string;
  /** Goes up with every edit. */
  revision: number;
}

/**
 * PersonalMachine includes offline Machines. Only an available one may
 * be chosen for a new Manager. Removing it never deletes the computer.
 */
export interface PersonalMachine {
  id: string;
  name: string;
  os: string;
  arch: string;
  online: boolean;
  available: boolean;
  /** A compatible older Host can still be online. */
  outdated?: boolean;
  /** How to update this personal computer. */
  reason?: string;
  /** The project using it, if any. */
  project?: string;
}

/** Phase is a part of a turn. A new one is announced as a change, at most once a second. */
export type Phase = "starting" | "inference" | "tools" | "compacting" | "settling" | "recovering";

/** Port is a TCP port on which a program on the Manager's Machine listens. */
export interface Port {
  port: number;
  /** Left out if it is not known. */
  process?: string;
}

/**
 * Preview says what access to the port is for. Gateway keeps the Machine with the
 * access that it gives, and names it with every connection. Then the access does
 * not carry over to a Machine that the Manager gets later.
 */
export interface Preview {
  machine: string;
  /**
   * What is left of the five seconds for asking the port and recording the access.
   * They begin when the Machine is awake.
   */
  left_ms: number;
}

export interface PreviewLimits {
  grants: Grants;
  /** Empty for every selectable granted model. */
  model?: string;
}

export interface PreviewModels {
  grants: Grants;
}

export interface Project {
  id: string;
  name: string;
  /** Such as "Europe/Berlin". Never empty. */
  timezone: string;
  avatar: Avatar;
  manager: string;
  /** Includes archived members. Excludes the Manager and subagents. */
  member_count: number;
  /** Goes up with every edit. */
  revision: number;
  /** Left out once the Manager's Machine is ready. */
  setup?: ProjectSetup;
  /** Markdown, only on GET of one project. */
  description?: string;
}

/**
 * ProjectGrants are the saved rules, independent of provider availability.
 * Restoring a model must restore its inactive rule, if any.
 */
export interface ProjectGrants {
  manager: Choice;
  grants: Grants;
  inactive: Grants;
  /** Only in Error.Current: the Manager would lose access. */
  confirm?: boolean;
}

/**
 * ProjectSetup describes initial provisioning, not whether an existing Machine
 * is online. If there is a problem, POST to provision with the attempt seen
 * here (zero before the first script). Only a failed setup script can be
 * replaced with the latest project script on retry.
 */
export interface ProjectSetup {
  /** The step that failed. Left out while work continues. */
  problem?: string;
  attempt: number;
  /** Why the script failed, when known. */
  reason?: string;
}

/**
 * ProjectTemplate shows the draft and latest build. Active means future
 * sandboxes use the last successful snapshot, even after a failed rebuild.
 */
export interface ProjectTemplate {
  revision: number;
  script: string;
  /** idle, queued, building, saving, cleaning, ready, failed or clearing */
  state: string;
  busy: boolean;
  active: boolean;
  /** The draft differs from the active script. */
  changed: boolean;
  built_at?: string;
  started_at?: string;
  logs?: string;
  error?: string;
}

export interface RenameAccount {
  revision: number;
  name: string;
}

/** Reply is the message that another one answers. */
export interface Reply {
  number: number;
  /** One line of up to 160 characters. */
  excerpt: string;
}

export interface Resource {
  id: string;
  revision: number;
  name: string;
  description: string;
  url: string;
  has_bearer_token: boolean;
  tool_count: number;
}

/** Supply at most one stdin. An empty stream is different from no input. */
export interface ResourceCall {
  tool: string;
  args?: string[];
  stdin?: string;
  stdin_base64?: string;
}

export interface ResourceDetail {
  resource: Resource;
  tools: ResourceTool[];
  /** human or manager */
  managed_by: string;
  manager: ResourceRights;
  members: string[];
  pending_revocations: number;
}

export interface ResourceResult {
  exit_code: number;
  stdout?: string;
  stderr?: string;
  stdout_base64?: string;
  stderr_base64?: string;
}

/** A stale revision gives a conflict. Reload the resource list. */
export interface ResourceRevision {
  revision: number;
}

export interface ResourceRights {
  use: boolean;
  delegate: boolean;
}

export interface ResourceSettings {
  ready: boolean;
  /** By name. */
  resources: Resource[];
}

export interface ResourceTool {
  name: string;
  summary: string;
  args?: string;
  details?: string;
  stdin: boolean;
}

/**
 * RestartMachine must explicitly confirm that running work will be lost.
 * The owner requests a normal disk save and a fresh resume, never a forced stop.
 */
export interface RestartMachine {
  confirm: boolean;
}

export interface RetryMachineSetup {
  attempt: number;
  use_project_setup: boolean;
}

/**
 * RetrySetup keeps the Machine. UseProjectSetup runs the script that the project has now
 * instead of the one that failed, and is "invalid" if no script has failed.
 */
export interface RetrySetup {
  use_project_setup: boolean;
}

/** SavedMachineDefaults never echoes the script, even on a conflict. */
export interface SavedMachineDefaults {
  revision: number;
}

/**
 * SendMessage also continues a stopped member and reopens an archived one.
 *
 * "denied" means that the next choice is not allowed or not offered any more, and
 * "invalid" also that an attachment has expired or was sent already. "conflict"
 * with Error.Current, a Member, means that the choice is not Change.Before any more.
 * "busy" means that it cannot change yet, because it is not known how a turn of the
 * member or its subagents ended. In all these cases nothing was sent, and after
 * "busy" the same request can be repeated.
 */
export interface SendMessage {
  /** Up to 2 MiB. */
  content: string;
  /** Up to 256. */
  attachments?: string[];
  change?: ChangeChoice;
}

/** Sender is one of the two sides of a conversation. */
export type Sender = "owner" | "member";

export interface SetCompaction {
  revision: number;
  /** Codex threshold or Claude window (at least 100000). Zero restores default. */
  tokens: number;
}

/**
 * Setup says what a new installation has so far. It reports what Core knows and
 * contacts nobody. The order of the steps is the client's business.
 */
export interface Setup {
  /** A provider account is connected. */
  accounts: boolean;
  /** Boat has a key. */
  boat: boolean;
  /** A GitHub account is connected. */
  github: boolean;
  /** The owner has a name. */
  owner: boolean;
  /**
   * The project that was created with the key "first-project". It stays here
   * after that project is deleted. Then new projects need a fresh key.
   */
  first_project?: string;
}

export interface SpendLimit {
  unit: string;
  used: string;
  limit: string;
  remaining_percent?: number;
  resets_at?: string;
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

/** Stop says why a member does not work. Only the reason that matters most is given. */
export interface Stop {
  reason: StopReason;
  /** Resuming, or a new message, continues it. Otherwise it continues by itself. */
  resume: boolean;
  /** When it continues by itself, if that is known. */
  until?: string;
}

export type StopReason = "paused" | "ready" | "limit_reached" | "retrying" | "checking" | "authentication_required" | "selection_denied" | "model_unavailable" | "provider_unavailable" | "archive_unavailable" | "images_unavailable" | "failed";

/**
 * StuckTurn is a turn of which Core could not find out how it ended. Its agent waits,
 * and cannot get another account or model. Usually that is because the account of the
 * turn does not work any more. Once it works again, resuming the agent can settle the turn.
 *
 * Otherwise a person can continue without it. Its messages are delivered again, and the
 * agent hears what the turn did, so that it checks before it repeats anything. Say that
 * the turn may have finished after all, and that its answer is lost then.
 */
export interface StuckTurn {
  turn: string;
  /** The name of the subagent, or empty for the member itself. */
  subagent?: string;
}

export interface Terminal {
  id: string;
  /** Someone uses it. Connecting to it takes it over. */
  attached: boolean;
}

/** TerminalEnd says why the connection to a terminal was closed. */
export type TerminalEnd = "exited" | "gone" | "detached" | "reassigned" | "disconnected" | "busy" | "unavailable" | "invalid";

export interface TerminalMessage {
  type: TerminalMessageType;
  /** With "ready". */
  id?: string;
  /** With "exit". Left out is 0. */
  code?: number;
}

export type TerminalMessageType = "ready" | "exit";

/** TerminalOpen starts a shell, or connects to one that is running. */
export interface TerminalOpen {
  /** Left out starts a new one. */
  id?: string;
  cols: number;
  rows: number;
}

export interface TerminalResize {
  /** "resize" */
  type: string;
  cols: number;
  rows: number;
}

/** Upload is a body that is the file itself, not JSON. */
export type Upload = Blob;

/**
 * Usage counts settled turns separately from pending ones. Null means no
 * measurement. Each missing count refers only to settled turns.
 */
export interface Usage {
  runs: number;
  pending: number;
  input_tokens: number | null;
  cached_input_tokens: number | null;
  cache_write_tokens: number | null;
  output_tokens: number | null;
  missing: MissingUsage;
}

export interface UsageShare {
  account: string;
  agent: string;
  provider: string;
  model: string;
  usage: Usage;
}

export interface ValidateChoice {
  grants: Grants;
  choice: Choice;
}

/** Work is a turn or a command that runs now. */
export interface Work {
  agent: string;
  /** Of the subagent. */
  name?: string;
  since: string;
  /** starting, inference, tools, compacting, settling, recovering, or bash for a command */
  phase: string;
  model?: string;
  command?: string;
  background?: boolean;
}

/** Every route that a browser may call. */
export interface Routes {
  "DELETE /v1/account-logins/{login}": { key: false };
  "POST /v1/account-logins/{login}": { key: false; request: AccountCode };
  "POST /v1/account-logins": { key: false; request: AccountSignIn };
  "PUT /v1/accounts/{account}/compaction": { key: false; request: SetCompaction; response: Account };
  "GET /v1/accounts/{account}/limits": { key: false; response: Limits };
  "GET /v1/accounts/{account}/models/{model}": { key: false; response: Model };
  "GET /v1/accounts/{account}/models": { key: false; response: Model[] };
  "POST /v1/accounts/{account}/sign-out": { key: false; response: Account };
  "DELETE /v1/accounts/{account}": { key: false };
  "GET /v1/accounts/{account}": { key: false; response: Account };
  "PATCH /v1/accounts/{account}": { key: false; request: RenameAccount; response: Account };
  "GET /v1/accounts": { key: false; response: AccountSettings };
  "GET /v1/boat": { key: false; response: BoatAccount };
  "PUT /v1/boat": { key: false; request: EditBoat; response: BoatAccount };
  "GET /v1/changes": { key: false; events: Change };
  "POST /v1/github/check": { key: false; response: GitHubSettings };
  "GET /v1/github/picture/{version}": { key: false };
  "DELETE /v1/github/sign-in/{login}": { key: false };
  "POST /v1/github/sign-in": { key: false; request: GitHubSignIn };
  "DELETE /v1/github/{account}": { key: false };
  "GET /v1/github": { key: false; response: GitHubSettings };
  "DELETE /v1/machine-links/{link}": { key: false };
  "GET /v1/machine-links": { key: false; response: MachineLink[] };
  "POST /v1/machine-links": { key: true; response: MachineLink };
  "GET /v1/owner/avatar/{version}": { key: false };
  "GET /v1/owner": { key: false; response: Owner };
  "PATCH /v1/owner": { key: false; request: EditOwner; response: Owner };
  "DELETE /v1/personal-machines/{machine}": { key: false };
  "GET /v1/personal-machines": { key: false; response: PersonalMachine[] };
  "GET /v1/projects/{project}/accounts/{account}/models/{model}": { key: false; response: Model };
  "GET /v1/projects/{project}/accounts/{account}/models": { key: false; response: Model[] };
  "PUT /v1/projects/{project}/accounts/{account}": { key: false; request: EditProjectGrants; response: ProjectGrants };
  "GET /v1/projects/{project}/accounts": { key: false; response: Account[] };
  "GET /v1/projects/{project}/attachments/{attachment}": { key: false };
  "POST /v1/projects/{project}/attachments": { key: false; request: Upload; response: Attachment };
  "GET /v1/projects/{project}/avatar/{version}": { key: false };
  "GET /v1/projects/{project}/grants": { key: false; response: ProjectGrants };
  "GET /v1/projects/{project}/machines": { key: false; response: MachineDefaults };
  "PATCH /v1/projects/{project}/machines": { key: false; request: EditMachineDefaults; response: SavedMachineDefaults };
  "GET /v1/projects/{project}/manager/ports": { key: false; response: Port[] };
  "GET /v1/projects/{project}/manager/terminal": { key: false };
  "DELETE /v1/projects/{project}/manager/terminals/{terminal}": { key: false };
  "GET /v1/projects/{project}/manager/terminals": { key: false; response: Terminal[] };
  "POST /v1/projects/{project}/members/{member}/abandon": { key: false; request: AbandonTurn; response: Member };
  "POST /v1/projects/{project}/members/{member}/machine/restart": { key: true; request: RestartMachine; response: MemberMachine };
  "GET /v1/projects/{project}/members/{member}/messages": { key: false; response: Conversation };
  "POST /v1/projects/{project}/members/{member}/messages": { key: true; request: SendMessage; response: Message };
  "POST /v1/projects/{project}/members/{member}/provision": { key: true; request: RetrySetup; response: MemberMachine };
  "PUT /v1/projects/{project}/members/{member}/read": { key: false; request: MarkRead };
  "POST /v1/projects/{project}/members/{member}/resume": { key: false; response: Member };
  "GET /v1/projects/{project}/members": { key: false; response: Member[] };
  "POST /v1/projects/{project}/members": { key: true; request: CreateMember; response: Member };
  "POST /v1/projects/{project}/provision": { key: true; request: RetryMachineSetup; response: Project };
  "POST /v1/projects/{project}/resources/{resource}/refresh": { key: false; request: ResourceRevision; response: Resource };
  "GET /v1/projects/{project}/resources/{resource}/tools": { key: false; response: ResourceTool[] };
  "DELETE /v1/projects/{project}/resources/{resource}": { key: false; request: ResourceRevision };
  "PATCH /v1/projects/{project}/resources/{resource}": { key: false; request: EditResource; response: Resource };
  "GET /v1/projects/{project}/resources": { key: false; response: ResourceSettings };
  "POST /v1/projects/{project}/resources": { key: true; request: CreateResource; response: Resource };
  "GET /v1/projects/{project}/template": { key: false; response: ProjectTemplate };
  "POST /v1/projects/{project}/template": { key: true; request: EditTemplate; response: ProjectTemplate };
  "DELETE /v1/projects/{project}": { key: false; request: DeleteProject };
  "GET /v1/projects/{project}": { key: false; response: Project };
  "PATCH /v1/projects/{project}": { key: false; request: EditProject; response: Project };
  "GET /v1/projects": { key: false; response: Project[] };
  "POST /v1/projects": { key: true; request: CreateProject; response: Project };
  "GET /v1/setup": { key: false; response: Setup };
  "GET /v1/status": { key: false; response: Status };
}
