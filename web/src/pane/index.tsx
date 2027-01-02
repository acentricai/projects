import {
  lazy,
  Suspense,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import * as Menu from "@radix-ui/react-dropdown-menu";
import * as Tabs from "@radix-ui/react-tabs";
import { Globe, PanelRight, Plus, SquareTerminal, X } from "lucide-react";
import { Button, ChunkBoundary, ScrollFade } from "../ui/index.ts";
import { useMachine } from "./useMachine.ts";
import { address } from "./address.ts";
import { BrowserView, type PageHistory } from "./BrowserView.tsx";
import "./pane.css";

const TerminalView = lazy(() => import("./TerminalView.tsx"));
const mac = /Mac|iPhone|iPad/.test(navigator.platform);
const views = {
  Browser: { icon: Globe, shortcut: mac ? "⇧⌘B" : "Ctrl Shift B" },
  Terminal: { icon: SquareTerminal, shortcut: mac ? "⌘J" : "Ctrl J" },
};
type View = keyof typeof views;
type Tab = { id: string; name: string } & (
  | { view: "Browser"; history: PageHistory; phone: boolean }
  | { view: "Terminal"; preferred: { current?: string } }
);
type Layout = { visible: boolean; tabs: Tab[]; active: string; wide: boolean };

function pageTitle(history: PageHistory) {
  const url = history.urls[history.at];
  return url && new URL(url).host.replace(/^www\./, "");
}

const choices = Object.keys(views) as View[];

function Option({ view }: { view: View }) {
  const { icon: Icon, shortcut } = views[view];
  return (
    <>
      <Icon aria-hidden="true" />
      <span className="grow">{view}</span>
      <span className="pane-key pane-shortcut" aria-hidden="true">
        {shortcut}
      </span>
    </>
  );
}
const widthKey = "projects-right-width";
function savedWidth() {
  try {
    const width = Number(localStorage.getItem(widthKey));
    if (width >= 252 && width <= 10000) return width;
  } catch {}
  return null;
}

/** A round trip between two chats keeps even unsaved input in the active page.
 * Older chats keep just tab state. No tickets or credentials go into storage. */
export function Panes({ project, member, blocked }: { project: string; member?: string; blocked: boolean }) {
  const [layouts] = useState(() => new Map<string, Layout>());
  const [recent, remember] = useState({ project, member, previous: "" });
  if (recent.project !== project || recent.member !== member) {
    const last = recent.member ? layouts.get(recent.project + "/" + recent.member) : undefined;
    const tab = last?.tabs.find(t => t.id === last.active);
    const keep = recent.project === project && tab?.view === "Browser" && pageTitle(tab.history);
    remember({ project, member, previous: keep && recent.member ? recent.member : "" });
  }
  if (!member) return null;
  // Moving an iframe within the DOM would reload it.
  return [member, recent.previous].filter(Boolean).sort().map(id => {
    const key = project + "/" + id;
    return (
      <Pane
        key={key}
        project={project}
        member={id}
        blocked={blocked}
        background={id !== member}
        initial={layouts.get(key)}
        save={layout => {
          if (layout.visible || layout.tabs.length) layouts.set(key, layout);
          else layouts.delete(key);
        }}
      />
    );
  });
}

function Pane({ project, member, blocked, background, initial, save }: {
  project: string; member: string; blocked: boolean; background: boolean;
  initial?: Layout; save: (layout: Layout) => void;
}) {
  const [visible, show] = useState(initial?.visible ?? false);
  const [tabs, setTabs] = useState<Tab[]>(initial?.tabs ?? []);
  const [active, select] = useState(initial?.active ?? "");
  const [preferred, resize] = useState(savedWidth);
  const [wide, widen] = useState(initial?.wide ?? false);
  useLayoutEffect(() => {
    save({ visible, tabs, active, wide });
  }, [visible, tabs, active, wide]);
  const [dragging, drag] = useState(false);
  const [available, measure] = useState(0);
  const panel = useRef<HTMLDivElement>(null);
  const toggle = useRef<HTMLButtonElement>(null);
  const open = visible && !blocked && !background;
  const overlay = available < 720;
  const limit = Math.max(252, available - 440);
  const clamp = (n: number) => Math.min(limit, Math.max(252, Math.round(n)));
  const width = clamp(preferred ?? (wide ? 600 : 344));
  const current = tabs.find((t) => t.id === active);

  const { problem, archived, asleep, wake } = useMachine(project, member, visible && !background, !!current);
  const archive = archived && <p className="pane-notice">This member is archived. You can still use the Machine.</p>;

  useLayoutEffect(() => {
    const frame = panel.current!.parentElement!;
    const size = new ResizeObserver(() => measure(frame.clientWidth));
    measure(frame.clientWidth);
    size.observe(frame);
    return () => size.disconnect();
  }, []);
  useLayoutEffect(() => {
    if (dragging) return;
    try {
      if (preferred == null) localStorage.removeItem(widthKey);
      else localStorage.setItem(widthKey, String(preferred));
    } catch {}
  }, [dragging, preferred]);
  useLayoutEffect(() => {
    if (!open || !overlay) return;
    const center = panel.current!.parentElement!.querySelector<HTMLElement>(".workspace-center")!;
    center.inert = true;
    return () => {
      center.inert = false;
    };
  }, [open, overlay]);
  useLayoutEffect(() => {
    if (!open) return;
    const pane = panel.current!;
    pane
      .querySelector('[role="tab"][data-state="active"]')
      ?.parentElement?.scrollIntoView({ block: "nearest", inline: "nearest" });
    focusInput();
  }, [open, active]);

  // A pointer activates a Radix tab on mousedown. Its native focus happens
  // after the layout effect, so also return focus on click.
  function focusInput() {
    panel.current
      ?.querySelector<HTMLElement>(
        '.pane-content[data-state="active"] [data-autofocus], .pane-content[data-state="active"] .term-session:not([hidden]) textarea',
      )
      ?.focus({ preventScroll: true });
  }

  function hide() {
    show(false);
    toggle.current?.focus({ preventScroll: true });
  }
  function add(view: View, url?: string) {
    show(true);
    if (asleep) wake();
    if (view === "Browser") widen(true);
    const same = tabs.filter((t) => t.view === view);
    if (same.length && view === "Terminal") {
      if (open && same[0].id === active) focusInput();
      select(same[0].id);
      return;
    }
    const id = crypto.randomUUID();
    let n = 2;
    while (same.some((t) => t.name === view + " " + n)) n++;
    const history = { urls: url ? [url] : [], at: 0 };
    const tab: Tab = view === "Browser"
      ? { id, view, history, phone: false, name: pageTitle(history) || (same.length ? view + " " + n : view) }
      : { id, view, name: view, preferred: {} };
    setTabs([...tabs, tab]);
    select(id);
  }
  function close(id: string) {
    const rest = tabs.filter((t) => t.id !== id);
    setTabs(rest);
    if (active === id) {
      const index = tabs.findIndex((t) => t.id === id);
      select((rest[index] ?? rest.at(-1))?.id ?? "");
    }
    if (!rest.length) {
      widen(false);
      hide();
    }
  }
  useEffect(() => {
    if (background || blocked) return;
    const frame = panel.current!.parentElement!;
    function link(e: MouseEvent) {
      if (e.defaultPrevented || !(e.target instanceof Element)) return;
      const href = e.target.closest(".message-body a")?.getAttribute("href");
      if (!href || !/^http:\/\//i.test(href)) return;
      const url = address(href);
      if (!url) return;
      e.preventDefault();
      add("Browser", url);
    }
    function keys(e: KeyboardEvent) {
      const modifier = (e.metaKey || e.ctrlKey) && !e.altKey;
      if (
        (!modifier && e.key !== "Escape") ||
        e.defaultPrevented ||
        e.repeat ||
        e.isComposing ||
        document.querySelector(':is([role="dialog"],[role="menu"]):not([data-state="closed"])')
      )
        return;
      if (e.key === "Escape" && overlay && open) hide();
      else if (modifier && e.code === "Backslash" && e.shiftKey) {
        if (open) hide();
        else show(true);
      } else if (modifier && e.code === "KeyJ" && !e.shiftKey) add("Terminal");
      else if (modifier && e.code === "KeyB" && e.shiftKey) add("Browser");
      else return;
      e.preventDefault();
      e.stopPropagation();
    }
    // Catch pane shortcuts before the terminal forwards them as shell input.
    window.addEventListener("keydown", keys, true);
    frame.addEventListener("click", link);
    return () => {
      frame.removeEventListener("click", link);
      window.removeEventListener("keydown", keys, true);
    };
  });
  return (
    <>
      {open && overlay && <div className="pane-shade" onClick={hide} />}
      <div
        ref={panel}
        role="complementary"
        aria-label="Right pane"
        id={background ? undefined : "right"}
        className="machine-pane"
        inert={!open}
        // Without its real size it would slide shut each time the page loads.
        hidden={background || !available}
        data-overlay={overlay || undefined}
        data-dragging={dragging || undefined}
        style={{ width: overlay ? undefined : open ? width : 0 }}
      >
        {!overlay && open && (
          <div
            className="pane-divider"
            role="separator"
            aria-label="Resize right pane"
            aria-orientation="vertical"
            aria-valuenow={width}
            aria-valuemin={252}
            aria-valuemax={limit}
            tabIndex={0}
            onDoubleClick={() => resize(null)}
            onKeyDown={(e) => {
              if (e.key === "ArrowLeft" || e.key === "ArrowRight") {
                e.preventDefault();
                resize(clamp(width + (e.key === "ArrowLeft" ? 24 : -24)));
              }
            }}
            onPointerDown={(e) => {
              if (e.button === 0 && e.isPrimary) {
                e.preventDefault();
                e.currentTarget.setPointerCapture(e.pointerId);
                drag(true);
              }
            }}
            onPointerMove={(e) => {
              if (e.currentTarget.hasPointerCapture(e.pointerId))
                resize(
                  clamp(
                    panel.current!.getBoundingClientRect().right - e.clientX,
                  ),
                );
            }}
            onPointerUp={() => drag(false)}
            onLostPointerCapture={() => drag(false)}
          />
        )}
        <div className="pane-clip">
          <div className="pane" style={{ width: overlay ? "100%" : width }}>
            {!current ? (
              <>
                <div className="pane-header" />
                <div className="pane-options">
                  {archive}
                  {problem ? <p className="pane-notice" role="status">{problem}</p> : asleep && (
                    <p className="pane-notice">The Machine is asleep. Open a tab to wake it.</p>
                  )}
                  {!problem && choices.map((view) => (
                    <button
                      className="pane-option"
                      key={view}
                      onClick={() => add(view)}
                    >
                      <Option view={view} />
                    </button>
                  ))}
                </div>
              </>
            ) : (
              <Tabs.Root
                value={active}
                onValueChange={select}
                className="pane-stack"
              >
                <div className="pane-header flex">
                  <ScrollFade axis="x" className="pane-scroll">
                    <Tabs.List
                      className="pane-tabs"
                      aria-label="Open in the right pane"
                    >
                      {tabs.map(({ view, id, name }) => {
                        const Icon = views[view].icon;
                        return (
                          <div
                            key={id}
                            className="pane-tab"
                            data-active={id === active || undefined}
                            onAuxClick={(e) => {
                              if (e.button === 1) close(id);
                            }}
                          >
                            <Tabs.Trigger
                              value={id}
                              onClick={focusInput}
                              onKeyDown={(e) => {
                                if (e.key === "Delete" || e.key === "Backspace") {
                                  e.preventDefault();
                                  close(id);
                                }
                              }}
                            >
                              <Icon aria-hidden="true" />
                              <span>{name}</span>
                            </Tabs.Trigger>
                            <button
                              className="pane-close"
                              aria-label={"Close " + name}
                              onClick={() => close(id)}
                            >
                              <X aria-hidden="true" />
                            </button>
                          </div>
                        );
                      })}
                    </Tabs.List>
                  </ScrollFade>
                  <Menu.Root modal={false}>
                    <Menu.Trigger asChild>
                      <Button
                        kind="ghost"
                        size="icon"
                        aria-label="Open another tab"
                      >
                        <Plus />
                      </Button>
                    </Menu.Trigger>
                    <Menu.Portal>
                      <Menu.Content
                        className="ade-popup pane-menu"
                        align="start"
                        sideOffset={6}
                        collisionPadding={10}
                        onCloseAutoFocus={(e) => e.preventDefault()}
                      >
                        {choices.map((view) => (
                          <Menu.Item
                            key={view}
                            className="pane-option"
                            onSelect={() => add(view)}
                          >
                            <Option view={view} />
                          </Menu.Item>
                        ))}
                      </Menu.Content>
                    </Menu.Portal>
                  </Menu.Root>
                </div>
                {archive}
                {problem || asleep ? (
                  <div className="pane-hint" role="status">
                    <p>{problem || "The Machine is asleep."}</p>
                    {!problem && <Button onClick={wake}>Wake Machine</Button>}
                  </div>
                ) : tabs.filter(t => !background || t.id === active).map((t) => (
                  <Tabs.Content
                    key={t.id}
                    value={t.id}
                    className="pane-content"
                    tabIndex={-1}
                    forceMount
                  >
                    {t.view === "Browser" ? (
                      <BrowserView
                        project={project}
                        member={member}
                        visible={open && active === t.id}
                        history={t.history}
                        phone={t.phone}
                        setHistory={history => setTabs(list => list.map(v => v.id === t.id ? { ...t, history, name: pageTitle(history) } : v))}
                        setPhone={phone => setTabs(list => list.map(v => v.id === t.id ? { ...t, phone } : v))}
                      />
                    ) : (
                      <ChunkBoundary title="Couldn’t open the terminal" backLabel="Close" onBack={() => close(t.id)}>
                        <Suspense
                          fallback={<div className="pane-hint">Connecting…</div>}
                        >
                          <TerminalView
                            project={project}
                            member={member}
                            preferred={t.preferred}
                            open={visible && !background}
                            active={open && active === t.id}
                            onLink={(url) => add("Browser", url)}
                            onEmpty={() => close(t.id)}
                          />
                        </Suspense>
                      </ChunkBoundary>
                    )}
                  </Tabs.Content>
                ))}
              </Tabs.Root>
            )}
          </div>
        </div>
      </div>
      {!background && (
        <div className="pane-toggle flex" inert={blocked}>
          <Button
            ref={toggle}
            kind="ghost"
            size="icon"
            aria-label={open ? "Close right pane" : "Open right pane"}
            aria-controls="right"
            aria-keyshortcuts="Control+Shift+Backslash Meta+Shift+Backslash"
            aria-expanded={open}
            onClick={() => (open ? hide() : show(true))}
          >
            <PanelRight aria-hidden="true" />
          </Button>
        </div>
      )}
    </>
  );
}
