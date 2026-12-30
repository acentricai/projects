import { useEffect, useRef, type ReactNode } from "react";
import { X } from "lucide-react";
import { ScrollFade } from "../ui/index.ts";

/** The header inside a right pane tab. */
export function PaneBar({
  children,
  actions,
}: {
  children: ReactNode;
  /** Kept in place on the right while the rest scrolls. */
  actions?: ReactNode;
}) {
  return (
    <div className="pane-bar">
      <ScrollFade axis="x" className="pane-scroll">
        <div className="pane-tabs">{children}</div>
      </ScrollFade>
      {actions && <div className="pane-actions">{actions}</div>}
    </div>
  );
}

/** One of several things open in a tab, such as a terminal or a file. */
export function BarTab({
  name,
  active,
  onSelect,
  onClose,
  children,
}: {
  name: string;
  active: boolean;
  onSelect: () => void;
  onClose: () => void;
  /** Shown before the name. */
  children?: ReactNode;
}) {
  const tab = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (active)
      tab.current?.scrollIntoView({ block: "nearest", inline: "nearest" });
  }, [active]);
  return (
    <div
      ref={tab}
      className="pane-bar-tab"
      data-active={active || undefined}
      onAuxClick={(e) => {
        if (e.button === 1) onClose();
      }}
    >
      <button type="button" aria-pressed={active} onClick={onSelect}>
        {children}
        {name}
      </button>
      <button
        type="button"
        className="pane-close"
        aria-label={`Close ${name}`}
        onClick={onClose}
      >
        <X aria-hidden="true" />
      </button>
    </div>
  );
}
