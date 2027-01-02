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
import { BrowserView } from "./BrowserView.tsx";
import "./pane.css";

const TerminalView = lazy(() => import("./TerminalView.tsx"));
const mac = /Mac|iPhone|iPad/.test(navigator.platform);
const views = {
  Browser: { icon: Globe, shortcut: mac ? "⇧⌘B" : "Ctrl Shift B" },
  Terminal: { icon: SquareTerminal, shortcut: mac ? "⌘J" : "Ctrl J" },
};
type View = keyof typeof views;
type Tab = { id: string; view: View; name: string; url?: string };
const choices = Object.keys(views) as View[];

function Option({ view }: { view: View }) {
  const { icon: Icon, shortcut } = views[view];
  return (
    <>
      <Icon aria-hidden="true" />
      <span className="grow">{view}</span>
      <span className="pane-key" aria-hidden="true">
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

/** For the Machine of one member. Mounted only on the Manager screen for now. A blocking dialog hides the panel
 * without closing it: keep existing terminal sessions attached. */
export function Pane({ project, member, blocked }: { project: string; member: string; blocked: boolean }) {
  const [visible, show] = useState(false);
  const [tabs, setTabs] = useState<Tab[]>([]);
  const [active, select] = useState("");
  const [preferred, resize] = useState(savedWidth);
  const [wide, widen] = useState(false);
  const [dragging, drag] = useState(false);
  const [available, measure] = useState(0);
  const panel = useRef<HTMLDivElement>(null);
  const toggle = useRef<HTMLButtonElement>(null);
  const open = visible && !blocked;
  const overlay = available < 720;
  const limit = Math.max(252, available - 440);
  const clamp = (n: number) => Math.min(limit, Math.max(252, Math.round(n)));
  const width = clamp(preferred ?? (wide ? 600 : 344));
  const current = tabs.find((t) => t.id === active);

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
    setTabs([
      ...tabs,
      { id, view, url, name: same.length ? view + " " + n : view },
    ]);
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
    function keys(e: KeyboardEvent) {
      const modifier = (e.metaKey || e.ctrlKey) && !e.altKey;
      if (
        (!modifier && e.key !== "Escape") ||
        blocked ||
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
    return () => window.removeEventListener("keydown", keys, true);
  });
  return (
    <>
      {open && overlay && <div className="pane-shade" onClick={hide} />}
      <div
        ref={panel}
        role="complementary"
        aria-label="Right pane"
        id="right"
        className="machine-pane"
        inert={!open}
        // Without its real size it would slide shut each time the page loads.
        hidden={!available}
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
                  {choices.map((view) => (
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
                {tabs.map((t) => (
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
                        initial={t.url}
                        visible={open && active === t.id}
                        onTitle={(name) =>
                          setTabs((list) =>
                            list.map((v) =>
                              v.id === t.id ? { ...v, name } : v,
                            ),
                          )
                        }
                      />
                    ) : (
                      <ChunkBoundary title="Couldn’t open the terminal" backLabel="Close" onBack={() => close(t.id)}>
                        <Suspense
                          fallback={<div className="pane-hint">Connecting…</div>}
                        >
                          <TerminalView
                            project={project}
                            member={member}
                            open={visible}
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
    </>
  );
}
