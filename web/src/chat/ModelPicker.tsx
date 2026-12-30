import { useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import * as Popover from "@radix-ui/react-popover";
import { Check, ChevronDown, Layers, Search } from "lucide-react";
import type { Choice, Model } from "../api/generated.ts";
import { Button, ProviderMark, ScrollFade } from "../ui/index.ts";
import { effortNames, providers, type ProviderId } from "../ui/providers.ts";
import "./model-picker.css";
import { allows, choiceOf, needsControls, readControls, reasoningOf, type Entry, type useModels } from "./models.ts";

type Edit = { key: string; effort?: string };

type Props = {
  project: string;
  models: ReturnType<typeof useModels>;
  /** The row of the choice, if the project may use it. */
  selected?: Entry;
  choice?: Choice;
  onChange: (next: Choice) => void;
  disabled: boolean;
  open: boolean;
  show: (open: boolean) => void;
};

function Mark({ provider }: { provider: ProviderId }) {
  return (
    <span className="model-mark">
      <ProviderMark provider={provider} />
    </span>
  );
}
function ReasoningSlider({
  levels,
  level,
  onCommit,
}: {
  levels: string[];
  level: number;
  onCommit: (value: number) => void;
}) {
  const last = levels.length - 1;
  const track = useRef<HTMLDivElement>(null);
  const grabOffset = useRef(0);
  const [drag, setDrag] = useState<number | null>(null);
  const position = drag ?? level;
  const nearest = Math.round(position);

  function positionAt(clientX: number) {
    const { left, width } = track.current!.getBoundingClientRect();
    const spacing = width / last;
    const raw = Math.max(
      0,
      Math.min(last, (clientX - left - grabOffset.current) / spacing),
    );
    // Gently pull toward nearby stops without a dead zone between them.
    const delta = Math.round(raw) - raw;
    const proximity = Math.max(0, 1 - (Math.abs(delta) * spacing) / 14);
    return raw + delta * proximity * 0.75;
  }

  function commit(value: number) {
    setDrag(null);
    if (value !== level) onCommit(value);
  }

  return (
    <>
      <div className="flex between">
        <span>Reasoning</span>
        <span>{levels[nearest]}</span>
      </div>
      <div
        className="effort-slider"
        role="slider"
        tabIndex={0}
        aria-label="Reasoning"
        aria-valuemin={0}
        aria-valuemax={last}
        aria-valuenow={nearest}
        aria-valuetext={levels[nearest]}
        data-dragging={drag !== null || undefined}
        onPointerDown={(e) => {
          if (!e.isPrimary || e.button !== 0) return;
          e.currentTarget.setPointerCapture(e.pointerId);
          const { left, width } = track.current!.getBoundingClientRect();
          const offset = e.clientX - (left + (width * position) / last);
          grabOffset.current = Math.abs(offset) <= 8 ? offset : 0;
          setDrag(positionAt(e.clientX));
        }}
        onPointerMove={(e) => {
          if (e.currentTarget.hasPointerCapture(e.pointerId))
            setDrag(positionAt(e.clientX));
        }}
        onPointerUp={(e) => {
          if (e.currentTarget.hasPointerCapture(e.pointerId))
            commit(Math.round(positionAt(e.clientX)));
        }}
        onLostPointerCapture={() => setDrag(null)}
        onKeyDown={(e) => {
          let next = level;
          switch (e.key) {
            case "Home":
            case "PageDown":
              next = 0;
              break;
            case "End":
            case "PageUp":
              next = last;
              break;
            case "ArrowLeft":
            case "ArrowDown":
              next = Math.max(0, level - 1);
              break;
            case "ArrowRight":
            case "ArrowUp":
              next = Math.min(last, level + 1);
              break;
            default:
              return;
          }
          e.preventDefault();
          if (drag === null) commit(next);
        }}
      >
        <div className="effort-track" ref={track}>
          <div
            className="effort-fill"
            style={{ width: `calc(${(position / last) * 100}% + 20px)` }}
          >
            <span className="effort-handle" />
          </div>
        </div>
      </div>
    </>
  );
}

const normalize = (name: string) =>
  name.toLowerCase().replace(/[^a-z0-9]/g, "");

function ModelMenu({
  models: { entries: models, loading, failed, refresh },
  selected,
  choice,
  onChange,
  show,
  controls,
  loadControls,
}: Omit<Props, "onChange"> & {
  onChange: (edit: Edit) => void;
  controls: Record<string, Model | null>;
  loadControls: (entry: Entry) => void;
}) {
  // A setting that is not allowed any more has to be picked again, also on the same model.
  const current = selected && choice && allows(controls[selected.key] ?? selected.model, choice) ? selected : undefined;
  function choose(entry: Entry) {
    if (entry !== current) onChange({ key: entry.key });
    show(false);
  }
  const [query, search] = useState("");
  const [grouped, group] = useState(true);
  const [inspected, inspect] = useState<string>();
  const id = useId();
  const list = useRef<HTMLDivElement>(null);
  const terms = query.trim().split(/\s+/).map(normalize);
  const matches = models.filter((m) => {
    const a = m.account;
    const label = normalize(
      [providers[a.provider].name, a.name, a.email, m.name, m.model.id].join(
        " ",
      ),
    );
    return terms.every((term) => label.includes(term));
  });
  const accounts = Array.from(new Set(matches.map((m) => m.account)));
  const groups = grouped
    ? accounts.map((a) => ({
        id: a.id,
        title:
          providers[a.provider].name +
          (accounts.some(
            (other) => other !== a && other.provider === a.provider,
          )
            ? " · " + (a.email || a.name)
            : ""),
        items: matches.filter((m) => m.account === a),
      }))
    : [
        {
          id: "all",
          title: "",
          items: matches.sort((a, b) => a.name.localeCompare(b.name)),
        },
      ];
  const rows = groups.flatMap((g) => g.items);
  const active =
    rows.find((m) => m.key === (inspected ?? selected?.key)) ?? rows[0];
  const optionId = (m: Entry) => id + "-" + models.indexOf(m);
  // Don't preview incidental rows crossed on the way to the details panel.
  const hoverTimer = useRef<number | undefined>(undefined);
  const cancelHover = () => window.clearTimeout(hoverTimer.current);
  useEffect(() => cancelHover, []);
  const reveal = useRef(true);
  useEffect(() => {
    if (
      !active ||
      active === selected ||
      !needsControls(active) ||
      controls[active.key] !== undefined
    )
      return;
    const timer = setTimeout(() => loadControls(active), 180);
    return () => clearTimeout(timer);
  }, [active?.key, selected?.key, controls]);
  useLayoutEffect(() => {
    if (reveal.current && active) {
      const el = list.current?.querySelector<HTMLElement>("[data-highlighted]");
      el?.scrollIntoView({ block: "nearest" });
      reveal.current = false;
    }
  });
  return (
    <>
      <div className="ade-popup picker-menu model-list">
        <div className="model-search flex">
          <Search aria-hidden="true" />
          <input
            type="text"
            role="combobox"
            aria-label="Search models"
            aria-expanded="true"
            aria-controls={id}
            aria-activedescendant={active ? optionId(active) : undefined}
            placeholder="Search models"
            autoComplete="off"
            value={query}
            onChange={(e) => {
              search(e.target.value);
              inspect(undefined);
              reveal.current = true;
            }}
            onKeyDown={(e) => {
              cancelHover();
              if (!active || e.nativeEvent.isComposing) return;
              if (e.key === "Enter") {
                e.preventDefault();
                choose(active);
                return;
              }
              if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return;
              e.preventDefault();
              const delta = e.key === "ArrowDown" ? 1 : -1;
              reveal.current = true;
              inspect(
                rows[(rows.indexOf(active) + delta + rows.length) % rows.length]
                  .key,
              );
            }}
          />
          <button
            type="button"
            className="flex"
            onClick={() => {
              reveal.current = true;
              group(!grouped);
            }}
          >
            <Layers />
            {grouped ? "By account" : "A–Z"}
          </button>
        </div>
        <ScrollFade className="model-scroll" onPointerLeave={cancelHover}>
          <div role="listbox" aria-label="Models" id={id} ref={list}>
            {groups.map(
              ({ id: groupId, title, items }) =>
                items.length > 0 && (
                  <div
                    className="model-group"
                    key={groupId}
                    role="group"
                    aria-label={title || "All models"}
                  >
                    {title && <div className="model-provider">{title}</div>}
                    {items.map((m) => (
                      <button
                        type="button"
                        key={m.key}
                        id={optionId(m)}
                        role="option"
                        tabIndex={-1}
                        aria-selected={m === current}
                        aria-label={m.name}
                        data-highlighted={m === active || undefined}
                        className="composer-model-option"
                        onPointerMove={(e) => {
                          if (e.pointerType !== "mouse" || active === m) return;
                          cancelHover();
                          if (e.movementX > 0)
                            hoverTimer.current = window.setTimeout(
                              () => inspect(m.key),
                              120,
                            );
                          else inspect(m.key);
                        }}
                        onPointerLeave={cancelHover}
                        onMouseDown={(e) => e.preventDefault()}
                        onClick={() => choose(m)}
                      >
                        <Mark provider={m.account.provider} />
                        <span className="model-label">{m.name}</span>
                        <span className="model-trailing flex">
                          {m === current && <Check />}
                        </span>
                      </button>
                    ))}
                  </div>
                ),
            )}
          </div>
          {!active && (
            <div className="model-empty" role="status">
              {loading
                ? "Loading models…"
                : models.length
                  ? "No models found"
                  : failed
                    ? "Couldn’t load models"
                    : "No models available"}
            </div>
          )}
          {(failed || (!models.length && !loading)) && (
            <Button kind="ghost" onClick={refresh}>
              Reload models
            </Button>
          )}
        </ScrollFade>
      </div>
      {active && (
        <Details
          key={active.key}
          entry={active}
          choice={active === selected ? choice : undefined}
          onChange={onChange}
          detail={controls[active.key]}
          retry={() => loadControls(active)}
        />
      )}
    </>
  );
}

function Details({
  entry,
  choice,
  onChange,
  detail,
  retry,
}: {
  entry: Entry;
  choice?: Choice;
  onChange: (edit: Edit) => void;
  detail?: Model | null;
  retry: () => void;
}) {
  const { levels, effort } = reasoningOf(detail ?? entry.model, choice);
  const { account, key } = entry;
  return (
    <section
      className="ade-popup picker-menu composer-details"
      data-provider={account.provider}
    >
      <div className="model-summary">
        <div className="composer-model-name flex">
          <Mark provider={account.provider} />
          {entry.name}
        </div>
        <span>{account.email || account.name}</span>
      </div>
      {needsControls(entry) && !detail ? (
        detail === null ? (
          <Button kind="ghost" onClick={retry}>
            Retry model controls
          </Button>
        ) : (
          <div className="model-configuration">Loading controls…</div>
        )
      ) : (
        levels.length > 0 && (
          <div className="model-configuration">
            {effort &&
              (levels.length > 1 ? (
                <ReasoningSlider
                  levels={levels.map((x) => effortNames[x] ?? x)}
                  level={levels.indexOf(effort)}
                  onCommit={(i) => onChange({ key, effort: levels[i] })}
                />
              ) : (
                <div className="flex between">
                  <span>Reasoning</span>
                  {effortNames[effort] ?? effort}
                </div>
              ))}
          </div>
        )
      )}
    </section>
  );
}

export function ModelPicker(props: Props) {
  const { open, show, selected, choice, project } = props;
  const { entries, loading } = props.models;
  const [controls, setControls] = useState<Record<string, Model | null>>(
    {},
  );
  // Some catalogs defer model controls until inspected. A click can select
  // a row and dismiss the menu before its hover delay elapses.
  const pending = useRef(new Set<string>());
  useEffect(() => {
    if (
      selected &&
      needsControls(selected) &&
      controls[selected.key] === undefined
    )
      void loadControls(selected);
  }, [selected?.key, controls]);
  async function loadControls(entry: Entry) {
    if (pending.current.has(entry.key)) return;
    pending.current.add(entry.key);
    const result = await readControls(project, entry).catch(() => null);
    pending.current.delete(entry.key);
    setControls((c) => ({ ...c, [entry.key]: result }));
  }
  function commit(edit: Edit) {
    const entry = entries.find((m) => m.key === edit.key);
    if (!entry || props.disabled) return;
    const { effort } = reasoningOf(controls[entry.key] ?? entry.model, entry.key === selected?.key ? choice : undefined);
    props.onChange(choiceOf(entry, edit.effort ?? effort));
  }
  const model = selected && (controls[selected.key] ?? selected.model);
  const level = model && choice && allows(model, choice) ? reasoningOf(model, choice).effort : undefined;
  const effort = level && (effortNames[level] ?? level);
  const name = selected?.name ?? (loading ? "Loading models…" : "Choose model");
  return (
    <Popover.Root
      open={open}
      onOpenChange={(value) => {
        if (!value || !props.disabled) show(value);
      }}
    >
      <Popover.Trigger
        className="model-trigger flex"
        aria-disabled={props.disabled}
        aria-label={["Model", name, effort].filter(Boolean).join(", ")}
      >
        {selected && <Mark provider={selected.account.provider} />}
        <span className="model-label">{name}</span>
        {effort && <span className="model-effort">{effort}</span>}
        <ChevronDown aria-hidden="true" />
      </Popover.Trigger>
      <Popover.Portal>
        <Popover.Content
          aria-label="Choose model"
          className="model-popup ade-popup"
          aria-busy={props.disabled}
          side="top"
          align="start"
          sideOffset={5}
          collisionPadding={10}
          onOpenAutoFocus={(e) => {
            if (matchMedia("(pointer: coarse)").matches) e.preventDefault();
          }}
        >
          <ModelMenu
            {...props}
            onChange={commit}
            controls={controls}
            loadControls={loadControls}
          />
        </Popover.Content>
      </Popover.Portal>
    </Popover.Root>
  );
}
