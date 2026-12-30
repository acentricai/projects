import { useEffect, useEffectEvent, useRef, useState } from "react";
import { Terminal } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import { WebLinksAddon } from "@xterm/addon-web-links";
import { Plus, SquareTerminal } from "lucide-react";
import { call, CallError, explain } from "../api/client.ts";
import type { Terminal as ShellInfo, TerminalMessage, TerminalOpen, TerminalResize } from "../api/generated.ts";
import { Button, useToast } from "../ui/index.ts";
import { address } from "./address.ts";
import { PaneBar, BarTab } from "./PaneBar.tsx";
import "@xterm/xterm/css/xterm.css";
import "./terminal.css";

const timeout = 90_000; // The Machine may need to wake up.
const retryDelay = 3000;

// Read once, retrying transient failures while this pane needs the result.
// A background refresh of a healthy shell must never start or take over a PTY.
function listShells(project: string, loaded: (items: ShellInfo[]) => void, delay = 0, failed?: (error: string) => void) {
  const controller = new AbortController();
  const { signal } = controller;
  let timer: number;
  async function read() {
    let items: ShellInfo[];
    try {
      items = await call("GET /v1/projects/{project}/manager/terminals", { params: { project }, timeout, signal });
    } catch (err) {
      if (signal.aborted) return;
      failed?.(explain(err));
      if (err instanceof CallError && ["busy", "offline", "timeout", "unreachable", "unavailable"].includes(err.code))
        timer = window.setTimeout(read, retryDelay);
      return;
    }
    if (!signal.aborted) loaded(items);
  }
  if (delay) timer = window.setTimeout(read, delay);
  else void read();
  return () => {
    controller.abort();
    clearTimeout(timer);
  };
}

type Shell = {
  key: string;
  id?: string;
  attached?: boolean;
  mounted?: boolean;
};
function blank(): Shell {
  return { key: crypto.randomUUID() };
}
function palette() {
  const css = getComputedStyle(document.documentElement);
  const color = (v: string) => css.getPropertyValue("--" + v).trim();
  return {
    background: color("app"),
    foreground: color("ink"),
    cursor: color("ink"),
    selectionBackground: color("ring") + "80",
  };
}

const hints = {
  connecting: "Connecting…",
  detached: "Terminal attached elsewhere.",
  disconnected: "Terminal disconnected. Reconnecting…",
  manual: "Terminal disconnected.",
  busy: "The machine is starting. Try again shortly.",
};

function Session({
  project,
  shell,
  onReady,
  onExit,
  onLink,
  active,
}: {
  project: string;
  shell: Shell;
  onReady: (id: string) => void;
  onExit: () => void;
  onLink: (url: string) => void;
  active: boolean;
}) {
  const host = useRef<HTMLDivElement>(null);
  const connected = useEffectEvent(onReady);
  const exited = useEffectEvent(onExit);
  const visit = useEffectEvent(onLink);
  const [retry, reconnect] = useState(0);
  const [status, setStatus] = useState<keyof typeof hints | "ready">(shell.attached ? "detached" : "connecting");
  useEffect(() => {
    if (active && status === "ready") host.current?.querySelector("textarea")?.focus({ preventScroll: true });
  }, [active, status]);
  useEffect(() => {
    if (!active || (status !== "disconnected" && status !== "busy")) return;
    // The shell could now belong to another window. Check before reattaching:
    // opening the socket directly would silently displace that window.
    return listShells(project, (items) => {
      const item = items.find((s) => s.id === shell.id);
      if (item?.attached) setStatus("detached");
      else if (shell.id && !item) exited();
      else reconnect((n) => n + 1);
    }, retryDelay);
  }, [active, project, shell.id, status, retry]);
  // The ready message fills in a new shell’s id. Only use it on the next connection.
  useEffect(() => {
    if (shell.attached && !retry) return;
    const container = host.current!;
    // Both text URLs and escape-sequence hyperlinks belong in our Browser.
    // Never use xterm's default window.open or accept a clipboard command.
    function activate(_event: MouseEvent, text: string) {
      const url = /^https?:\/\//i.test(text) && address(text);
      if (url) visit(url);
    }
    const term = new Terminal({
      fontFamily: '"Geist Mono Variable", monospace',
      fontSize: 12,
      lineHeight: 1.35,
      cursorBlink: true,
      theme: palette(),
      scrollback: 5000,
      linkHandler: { activate },
    });
    const fit = new FitAddon();
    term.loadAddon(fit);
    term.loadAddon(new WebLinksAddon(activate));
    term.parser.registerOscHandler(52, () => true);
    term.open(container);
    const theme = new MutationObserver(() => (term.options.theme = palette()));
    theme.observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme"] });
    let socket: WebSocket | undefined;
    let timer: number | undefined;
    let creating = false;
    let ready = false;
    let closed = false;
    setStatus("connecting");
    const encoder = new TextEncoder();
    term.onData((text) => {
      if (ready) socket?.send(encoder.encode(text));
    });
    term.onBinary((data) => {
      if (ready) socket?.send(Uint8Array.from(data, (c) => c.charCodeAt(0)));
    });
    function resize() {
      if (!ready) return;
      const message: TerminalResize = { type: "resize", cols: term.cols, rows: term.rows };
      socket?.send(JSON.stringify(message));
    }
    term.onResize(resize);
    function end(reason: string) {
      if (closed) return;
      closed = true;
      ready = false;
      clearTimeout(timer);
      if (reason === "exited" || reason === "gone") exited();
      else if (reason === "detached" || reason === "busy") setStatus(reason);
      // If a new-shell request lost its ready reply, repeating it could
      // start a second shell. Only retry an unambiguous refusal in that case.
      else if (reason === "unavailable" || (!creating && (!reason || reason === "disconnected"))) setStatus("disconnected");
      else setStatus("manual");
    }
    // Wait for layout before opening the PTY. React may immediately dispose a mount.
    const observer = new ResizeObserver(() => {
      if (closed || !container.clientWidth || !container.clientHeight) return;
      fit.fit();
      if (socket) return;
      const ws = new WebSocket(`/v1/projects/${encodeURIComponent(project)}/manager/terminal`);
      socket = ws;
      timer = window.setTimeout(() => {
        end("");
        ws.close();
      }, timeout);
      ws.binaryType = "arraybuffer";
      ws.onopen = () => {
        const open: TerminalOpen = { id: shell.id, cols: term.cols, rows: term.rows };
        if (closed) return;
        creating = !open.id;
        ws.send(JSON.stringify(open));
      };
      ws.onmessage = (e) => {
        if (closed) return;
        if (typeof e.data !== "string") {
          if (ready) term.write(new Uint8Array(e.data));
          return;
        }
        const message: TerminalMessage = JSON.parse(e.data);
        if (!ready && message.type === "ready" && message.id) {
          clearTimeout(timer);
          creating = false;
          ready = true;
          connected(message.id);
          setStatus("ready");
          resize(); // Layout could have changed since open.
        } else if (message.type === "exit") end("exited");
      };
      ws.onclose = (e) => end(e.reason);
    });
    observer.observe(container);
    return () => {
      closed = true;
      ready = false;
      clearTimeout(timer);
      observer.disconnect();
      theme.disconnect();
      socket?.close();
      term.dispose();
    };
  }, [project, shell.key, shell.attached, retry]);
  return (
    <div className="term-body">
      <div className="term-host" ref={host} aria-label="Shell" role="group" />
      {status !== "ready" && (
        <div className="pane-hint" role="status">
          <SquareTerminal />
          <p>{hints[status]}</p>
          {status !== "connecting" && (
            <Button onClick={() => reconnect((n) => n + 1)}>
              {status === "detached" ? "Take over" : "Reconnect"}
            </Button>
          )}
        </div>
      )}
    </div>
  );
}

// Keep a session mounted from the first selection, including while it waits for ready.
function pick(list: Shell[], shell?: Shell) {
  return {
    list: list.map((s) => (s === shell ? { ...s, mounted: true } : s)),
    selected: shell?.key,
  };
}

export default function TerminalView({
  project,
  open,
  active,
  onLink,
  onEmpty,
}: {
  project: string;
  open: boolean;
  active: boolean;
  onLink: (url: string) => void;
  onEmpty: () => void;
}) {
  const [tabs, set] = useState<ReturnType<typeof pick>>();
  const [error, failure] = useState("");
  const [attempt, retry] = useState(0);
  const notify = useToast();
  const attach = open && (active || !!tabs);
  const preferred = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (tabs) preferred.current = tabs.list.find((s) => s.key === tabs.selected)?.id;
  }, [tabs]);
  useEffect(() => {
    if (!attach) return;
    failure("");
    const stop = listShells(project, (items) => {
      const list: Shell[] = items.map((item) => ({ ...item, key: item.id }));
      if (!list.length) list.push(blank());
      set(pick(list, list.find((s) => s.id === preferred.current) ?? list.find((s) => !s.attached) ?? list[0]));
    }, 0, failure);
    return () => {
      stop();
      set(undefined);
    };
  }, [project, attach, attempt]);
  useEffect(() => {
    if (tabs && !tabs.list.length) onEmpty();
  }, [tabs, onEmpty]);
  function remove(key: string) {
    // DELETE and the socket's exit can arrive in either order.
    set((prev) => {
      if (!prev) return;
      const index = prev.list.findIndex((s) => s.key === key);
      if (index < 0) return prev;
      const list = prev.list.filter((s) => s.key !== key);
      return prev.selected === key ? pick(list, list[index] ?? list.at(-1)) : { ...prev, list };
    });
  }
  async function close(shell: Shell) {
    try {
      if (shell.id)
        await call("DELETE /v1/projects/{project}/manager/terminals/{terminal}", {
          params: { project, terminal: shell.id },
          timeout,
        });
      remove(shell.key);
    } catch (err) {
      notify(explain(err), true);
    }
  }
  if (!tabs)
    return (
      <div className="pane-hint">
        <SquareTerminal />
        <p>{error || "Connecting…"}</p>
        {error && <Button onClick={() => retry((n) => n + 1)}>Try again</Button>}
      </div>
    );
  const { list, selected } = tabs;
  return (
    <>
      <PaneBar>
        {list.map((shell, i) => (
          <BarTab
            key={shell.key}
            name={i ? "Shell " + (i + 1) : "Shell"}
            active={shell.key === selected}
            onSelect={() => set(pick(list, shell))}
            onClose={() => void close(shell)}
          />
        ))}
        <Button
          kind="ghost"
          size="icon"
          aria-label="New terminal"
          onClick={() => {
            const s = blank();
            set(pick([...list, s], s));
          }}
        >
          <Plus />
        </Button>
      </PaneBar>
      {list.map((shell) => (
        <div className="term-session" key={shell.key} hidden={selected !== shell.key}>
          {shell.mounted && (
            <Session
              project={project}
              active={active && selected === shell.key}
              shell={shell}
              onLink={onLink}
              onReady={(id) =>
                set((prev) => prev && {
                  ...prev,
                  list: prev.list.map((s) => (s.key === shell.key ? { ...s, id } : s)),
                })
              }
              onExit={() => remove(shell.key)}
            />
          )}
        </div>
      ))}
    </>
  );
}
