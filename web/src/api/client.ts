import type { Error as ErrorBody, ErrorCode, Routes } from "./generated.ts";

type Params<Path> = Path extends `${string}{${infer Name}}${infer Rest}` ? Name | Params<Rest> : never;

type Part<R extends keyof Routes, Name> = Name extends keyof Routes[R] ? Routes[R][Name] : undefined;

/** What a call to a route needs. TypeScript asks for exactly what the route declares. */
export type Options<R extends keyof Routes> = { signal?: AbortSignal } & ([Params<R>] extends [never]
  ? unknown
  : { params: Record<Params<R>, string> }) &
  (Routes[R] extends { request: infer Body } ? { body: Body } : unknown) &
  // Choose the key once per intention, with crypto.randomUUID(), and use it again when repeating the call.
  (Routes[R] extends { key: true } ? { key: string } : unknown);

type Calls = { [R in keyof Routes]: Routes[R] extends { events: unknown } ? never : R }[keyof Routes];

export class CallError extends Error {
  readonly code: ErrorCode;
  constructor(code: ErrorCode, message: string) {
    super(message);
    this.code = code;
  }
}

/** Calls a route of Core, such as call("GET /v1/status", {}). It throws a CallError. */
export async function call<R extends Calls>(route: R, options: Options<R>): Promise<Part<R, "response">> {
  const { params, body, key, signal } = options as {
    params?: Record<string, string>;
    body?: unknown;
    key?: string;
    signal?: AbortSignal;
  };
  const [method, path] = route.split(" ") as [string, string];
  const headers: Record<string, string> = {};
  if (body !== undefined) headers["Content-Type"] = "application/json";
  if (key !== undefined) headers["Idempotency-Key"] = key;
  const url = path.replace(/\{(\w+)\}/g, (_, name: string) => encodeURIComponent(params?.[name] ?? ""));
  const response = await fetch(url, { method, headers, signal, body: body === undefined ? undefined : JSON.stringify(body) });
  if (response.ok) return (response.status === 204 ? undefined : await response.json()) as Part<R, "response">;
  const failure = (await response.json().catch(() => null)) as ErrorBody | null;
  throw new CallError(failure?.code ?? "internal", failure?.message ?? response.statusText);
}
