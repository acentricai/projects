import {
  useEffect,
  useState,
  type ReactNode,
  type ComponentProps,
} from "react";
import {
  ArrowLeft,
  ArrowRight,
  ExternalLink,
  Globe,
  RotateCw,
  Smartphone,
} from "lucide-react";
import { Button, useToast } from "../ui/index.ts";
import { call, CallError, explain, request } from "../api/client.ts";
import type { Port } from "../api/generated.ts";
import { address, visitAddress } from "./address.ts";
import { readMachine, timeout } from "./machine.ts";
import "./browser.css";

function IconButton({
  label,
  children,
  ...props
}: ComponentProps<typeof Button> & { label: string; children: ReactNode }) {
  return (
    <Button
      kind="ghost"
      size="icon"
      title={label}
      aria-label={label}
      {...props}
    >
      {children}
    </Button>
  );
}

type Listing = { ports: Port[]; at: Date };

/** The ports when somebody opened or reloaded the list. It is not kept up to date,
 * because that would keep the Machine awake. So it says from when it is. */
function PortList({ listing, error, visit }: { listing?: Listing; error: string; visit: (text: string) => void }) {
  if (!listing?.ports.length) return (
    <div className="pane-hint">
      <Globe />
      <p>{error || "Enter an address to open a page."}</p>
    </div>
  );
  return (
    <div className="pane-options browser-options">
      {listing.ports.map(({ port, process }) => (
        <button type="button" key={port} className="pane-option" onClick={() => visit("localhost:" + port)}>
          <i className="browser-live" />
          <span className="grow">localhost:{port}</span>
          <span className="pane-key">{process}</span>
        </button>
      ))}
      <p className="browser-checked">
        {error || `Checked at ${listing.at.toLocaleTimeString([], { timeStyle: "short" })}`}
      </p>
    </div>
  );
}

// Only Gateway chooses the origin. Exchange the single-use ticket there, never
// in a URL or at a redirect destination, before sending the frame anywhere.
async function preview(project: string, member: string, url: URL, signal: AbortSignal, preparing: () => void) {
  type Reply = { origin: string; ticket: string } | { preparing: string };
  const path = `/v1/projects/${encodeURIComponent(project)}/members/${encodeURIComponent(member)}/previews`;
  const port = Number(url.port || 80);
  let reply = await request<Reply>("POST", path, { body: { port }, signal, timeout });
  if ("preparing" in reply) {
    preparing();
    // Chrome gives up on long TLS handshakes. Wait on the main origin
    // instead, without asking the Machine to check its port again.
    const deadline = Date.now() + 180_000;
    do {
      await new Promise((resolve) => setTimeout(resolve, 1000));
      signal.throwIfAborted();
      const remaining = deadline - Date.now();
      if (remaining <= 0) throw new CallError("timeout", "The preview certificate was not ready in time. Try again.");
      reply = await request<Reply>("POST", path, { body: { port, preparing: reply.preparing }, signal, timeout: remaining });
    } while ("preparing" in reply);
  }
  const { origin, ticket } = reply;
  // This is an origin from Gateway, not typed input. In particular it
  // may include an explicit default port, or be under preview.localhost.
  const target = new URL(origin);
  if (target.protocol !== "https:" || target.origin === location.origin || target.href !== target.origin + "/" || !ticket)
    throw new Error();
  const response = await fetch(target.origin + "/.well-known/projects-preview", {
    method: "POST",
    credentials: "include",
    redirect: "error",
    body: ticket,
    signal: AbortSignal.any([signal, AbortSignal.timeout(90_000)]),
  });
  if (response.status !== 204) throw new Error();
  // Append, don't resolve: even a path beginning with // stays on this origin.
  return target.origin + url.href.slice(url.origin.length);
}

function short(url: string) {
  return url.replace(/^https?:\/\//, "").replace(/^([^/?#]+)\/$/, "$1");
}

export type PageHistory = { urls: string[]; at: number };

export function BrowserView({
  project,
  member,
  history, setHistory,
  phone, setPhone,
  visible,
}: {
  project: string;
  member: string;
  history: PageHistory;
  setHistory: (next: PageHistory) => void;
  phone: boolean;
  setPhone: (next: boolean) => void;
  visible: boolean;
}) {
  const notify = useToast();
  const [typed, type] = useState<string | null>(null);
  const { urls, at } = history;
  const url = urls[at];
  const [listing, list] = useState<Listing>();
  const [listError, failure] = useState("");
  const [asked, ask] = useState(0);
  const listed = visible && !url;
  const [visited, markVisited] = useState(false);
  const load = visible || visited;
  useEffect(() => {
    if (visible) markVisited(true);
  }, [visible]);
  useEffect(() => {
    if (!listed) return;
    return readMachine(
      (signal) => call("GET /v1/projects/{project}/members/{member}/ports", { params: { project, member }, signal, timeout }),
      (ports) => {
        failure("");
        list({ ports, at: new Date() });
      },
      0, failure,
    );
  }, [project, member, listed, asked]);
  const [result, setResult] = useState<{
    navigation: typeof history;
    src?: string;
    error?: string;
    loaded?: boolean;
    preparing?: boolean;
  }>();
  // Never reuse a previous frame source while waiting for a new preview.
  const page = result?.navigation === history ? result : undefined;
  function reload() {
    if (url) setHistory({ urls, at });
    else ask((n) => n + 1);
  }
  function visit(text: string) {
    const next = address(text);
    if (!next) return notify("Enter a localhost port or HTTPS address.", true);
    setHistory(visitAddress(history, next));
  }
  useEffect(() => {
    if (!load || !url) return;
    const parsed = new URL(url);
    if (parsed.hostname !== "localhost") {
      setResult({ navigation: history, src: url });
      return;
    }
    const controller = new AbortController();
    const { signal } = controller;
    void preview(project, member, parsed, signal, () => {
      if (!signal.aborted) setResult({ navigation: history, preparing: true });
    }).then(
      (src) => {
        if (!signal.aborted) setResult({ navigation: history, src });
      },
      (err) => {
        if (!signal.aborted) setResult({
          navigation: history,
          error: err instanceof CallError
            ? explain(err)
            : "Couldn’t connect to this preview.",
        });
      },
    );
    return () => controller.abort();
  }, [load, url, history, project, member]);
  const pending = !!url && !page?.loaded && !page?.error;
  return (
    <>
      <div className="pane-bar browser-bar">
        <IconButton
          label="Back"
          disabled={at < 1}
          onClick={() => setHistory({ urls, at: at - 1 })}
        >
          <ArrowLeft />
        </IconButton>
        <IconButton
          label="Forward"
          disabled={at >= urls.length - 1}
          onClick={() => setHistory({ urls, at: at + 1 })}
        >
          <ArrowRight />
        </IconButton>
        <IconButton label="Reload" onClick={reload}>
          <RotateCw className={pending ? "spin" : undefined} />
        </IconButton>
        <form
          className="browser-address"
          onSubmit={(e) => {
            e.preventDefault();
            visit(typed ?? url ?? "");
            (document.activeElement as HTMLElement)?.blur();
          }}
        >
          <label className="flex">
            <input
              value={typed ?? (url ? short(url) : "")}
              placeholder="Enter an address"
              aria-label="Address"
              data-autofocus={url ? undefined : true}
              inputMode="url"
              autoCapitalize="off"
              autoComplete="off"
              autoCorrect="off"
              spellCheck={false}
              onFocus={(e) => {
                const field = e.currentTarget;
                type(field.value);
                field.select();
              }}
              onBlur={() => type(null)}
              onChange={(e) => type(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Escape") {
                  e.preventDefault();
                  e.currentTarget.blur();
                }
              }}
            />
          </label>
        </form>
        <IconButton
          label="Phone size"
          aria-pressed={phone}
          disabled={!url}
          onClick={() => setPhone(!phone)}
        >
          <Smartphone />
        </IconButton>
        <IconButton
          label="Open in your browser"
          disabled={!page?.src}
          onClick={() => window.open(page?.src, "_blank", "noopener,noreferrer")}
        >
          <ExternalLink />
        </IconButton>
      </div>
      {!url ? (
        visible && <PortList listing={listing} error={listError} visit={visit} />
      ) : !page?.src ? (
        <div className="pane-hint">
          <Globe />
          <p>{page?.error ?? (page?.preparing ? "Preparing a secure address…" : "Connecting…")}</p>
          {page?.error && <Button onClick={reload}>Try again</Button>}
        </div>
      ) : (
        <div className="browser-page" data-phone={phone || undefined}>
          <iframe
            title={short(url)}
            src={page.src}
            sandbox="allow-scripts allow-forms allow-popups allow-same-origin allow-downloads"
            referrerPolicy="no-referrer"
            onLoad={() => setResult({ ...page, loaded: true })}
          />
        </div>
      )}
    </>
  );
}
