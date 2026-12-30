import { useEffect, useRef, type ReactNode } from "react";
import { X } from "lucide-react";
import { ScrollFade } from "../ui/index.ts";

/** The header inside a right pane tab. */
export function PaneBar({ children }: { children: ReactNode }) {
  return (
    <div className="pane-bar">
      <ScrollFade axis="x" className="pane-scroll">
        <div className="pane-tabs">{children}</div>
      </ScrollFade>
    </div>
  );
}

/** One of the open shells in the Terminal tab. */
export function BarTab({
  name,
  active,
  onSelect,
  onClose,
}: {
  name: string;
  active: boolean;
  onSelect: () => void;
  onClose: () => void;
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
