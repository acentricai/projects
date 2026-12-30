import type { ErrorCode, Routes } from "./generated.ts";

type Params<Path> = Path extends `${string}{${infer Name}}${infer Rest}` ? Name | Params<Rest> : never;

type Part<R extends keyof Routes, Name> = Name extends keyof Routes[R] ? Routes[R][Name] : undefined;

type Common = {
  signal?: AbortSignal;
  /** Milliseconds, 30 seconds by default. Give slow operations longer than Core takes to report a failure. */
  timeout?: number;
};

/** What follows the "?". Undefined leaves a name out. The generated types do not list these names yet. */
type Search = Record<string, string | number | boolean | undefined>;

/** What a call to a route needs. TypeScript asks for exactly what the route declares. */
export type Options<R extends keyof Routes> = Common & { query?: Search } & ([Params<R>] extends [never]
  ? unknown
  : { params: Record<Params<R>, string> }) &
  (Routes[R] extends { request: infer Body } ? { body: Body } : unknown) &
  // Choose the key once per intention, with crypto.randomUUID(), and use it again when repeating the call.
  (Routes[R] extends { key: true } ? { key: string } : unknown);

type Calls = { [R in keyof Routes]: Routes[R] extends { events: unknown } ? never : R }[keyof Routes];

/** What Gateway answers itself, without a message, and what people read then. */
const gatewayErrors = {
  signed_out: "This device was signed out.",
  already_paired: "This browser is already paired.",
  invalid_key: "That key is invalid or expired. Check it or get a new one.",
  invalid_name: "Enter a device name of up to 100 characters.",
  too_many_tries: "Too many attempts. Try again in a minute.",
};

export type FailureCode = ErrorCode | keyof typeof gatewayErrors | "unreachable";

const unreachable = "Can’t reach your core. Try again.";

export class CallError extends Error {
  readonly code: FailureCode;
  /** After a conflict about a revision: the object as it is now, in the form of the route's response. */
  readonly current?: unknown;
  constructor(code: FailureCode, message: string, current?: unknown) {
    super(message);
    this.code = code;
    this.current = current;
  }
}

/** Core words its messages for a log line, such as "the Machine is offline". */
function sentence(message: string) {
  const text = message.trim();
  return text[0]?.toUpperCase() + text.slice(1) + (/[.!?…]$/.test(text) ? "" : ".");
}

/** The text for a failure. A screen can say it in its own words by code. */
export function explain(error: unknown, words: Partial<Record<FailureCode, string>> = {}) {
  if (!(error instanceof CallError)) return unreachable;
  return words[error.code] ?? error.message;
}

const changes = new WeakMap<AbortSignal, number>();

/**
 * Lowest Projects-Change header seen on successful requests that used this signal.
 * Absent if any request with this signal lacked a numeric header, so callers
 * reconcile conservatively instead of assuming the read is up to date.
 */
export function readChangeHeader(signal: AbortSignal): number | undefined {
  const value = changes.get(signal);
  return value !== undefined && value >= 0 ? value : undefined;
}

function recordChange(signal: AbortSignal | undefined, response: Response) {
  if (!signal) return;
  const raw = response.headers.get("Projects-Change");
  const parsed = raw !== null && /^\d+$/.test(raw) ? Number(raw) : -1;
  const prev = changes.get(signal);
  if (prev === undefined) changes.set(signal, parsed);
  else if (prev < 0 || parsed < 0) changes.set(signal, -1);
  else changes.set(signal, Math.min(prev, parsed));
}

let signedOut = () => {};
/** Calls f whenever an answer says that this browser is not paired any more. */
export function onSignedOut(f: () => void) {
  signedOut = f;
  return () => {
    if (signedOut === f) signedOut = () => {};
  };
}

/** Calls a route of Core, such as call("GET /v1/status", {}). It throws a CallError. */
export async function call<R extends Calls>(route: R, options: Options<R>): Promise<Part<R, "response">> {
  const { params, query = {}, ...rest } = options as Common & {
    params?: Record<string, string>;
    query?: Search;
    body?: unknown;
    key?: string;
  };
  const [method, path] = route.split(" ") as [string, string];
  const url = path.replace(/\{(\w+)\}/g, (_, name: string) => encodeURIComponent(params?.[name] ?? ""));
  const search = new URLSearchParams();
  for (const [name, value] of Object.entries(query)) if (value !== undefined) search.set(name, String(value));
  return request(method, search.size ? `${url}?${search}` : url, rest);
}

/** For what has no route in core/api: Gateway's own addresses. */
export async function request<T>(
  method: string,
  url: string,
  { body, key, signal, timeout = 30_000 }: Common & { body?: unknown; key?: string } = {},
): Promise<T> {
  const headers: Record<string, string> = {};
  const raw = body instanceof Blob;
  if (body !== undefined && !raw) headers["Content-Type"] = "application/json";
  if (key !== undefined) headers["Idempotency-Key"] = key;
  const deadline = AbortSignal.timeout(timeout);
  try {
    const response = await fetch(url, {
      method,
      headers,
      credentials: "same-origin",
      redirect: "error",
      body: body === undefined || raw ? body : JSON.stringify(body),
      signal: signal ? AbortSignal.any([signal, deadline]) : deadline,
    });
    if (response.ok) {
      recordChange(signal, response);
      return (response.status === 204 ? undefined : await response.json()) as T;
    }
    throw await failure(response);
  } catch (error) {
    if (error instanceof CallError || signal?.aborted) throw error;
    // After a timeout the request may still have had an effect.
    throw new CallError(deadline.aborted ? "timeout" : "unreachable", unreachable);
  }
}

async function failure(response: Response) {
  const { code, message, current } = ((await response.json().catch(() => null)) ?? {}) as {
    code?: FailureCode;
    message?: string;
    current?: unknown;
  };
  if (code === "signed_out") signedOut();
  if (!code && response.status === 404) return new CallError("not_found", "This does not exist.");
  // Without a code, something in front of Core answered.
  if (!code) return new CallError("unreachable", unreachable);
  const known = code === "internal" ? "Something went wrong in your core. Try again." : gatewayErrors[code as keyof typeof gatewayErrors];
  return new CallError(code, known ?? (message ? sentence(message) : unreachable), current);
}
