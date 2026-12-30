import { Check, ChevronRight } from "lucide-react";
import { useState } from "react";
import { call } from "../api/client.ts";
import type { Model, ModelGrant } from "../api/generated.ts";
import { Button } from "../ui/index.ts";
import { effortNames, modelName } from "../ui/providers.ts";
import "./model-access.css";

/** The allowed models of one account. */
export type ModelGrants = Record<string, ModelGrant>;

type Props = {
  model: Model;
  missing?: boolean;
  account: string;
  grants: ModelGrants;
  /** The settings that a model gets back when it is allowed again. */
  earlier?: ModelGrants;
  /** With this, the settings of a model are a page of their own: the ID of the open one, and how to open one. */
  controlsPage?: { id: string; open: (id: string) => void };
  save: (change: (grants: ModelGrants) => ModelGrants) => void;
};

/** Allows or forbids one model and its reasoning levels. */
export function ModelRow({ model, missing, account, grants, earlier = {}, controlsPage, save }: Props) {
  const [expanded, setExpanded] = useState(false);
  const open = controlsPage ? controlsPage.id === model.id : expanded;
  const [detail, setDetail] = useState<Model>();
  const [checking, setChecking] = useState(false);
  const [failed, setFailed] = useState(false);
  const { id, reasoning, persistent, default_reasoning } = detail ?? model;
  const label = modelName(detail ?? model);
  const enabled = Object.hasOwn(grants, id);
  const rule = (enabled ? grants[id] : earlier[id]) ?? {};
  const levels = [...(reasoning ?? []), ...(persistent ? ["persistent"] : [])];
  const disabled = new Set(rule.disabled_reasoning);
  if (rule.disable_persistent) disabled.add("persistent");
  const allowed = levels.filter((level) => !disabled.has(level));
  const unknown = reasoning === null;
  const options = !missing && (levels.length > 0 || unknown);

  async function check() {
    setChecking(true);
    setFailed(false);
    try {
      setDetail(await call("GET /v1/accounts/{account}/models/{model}", { params: { account, model: id } }));
    } catch {
      setFailed(true);
    } finally {
      setChecking(false);
    }
  }

  // Save the requested direction, not a blind toggle: a project edit may
  // run again after an earlier edit is rejected or cancelled.
  function toggle() {
    save((current) => {
      if (Object.hasOwn(current, id) !== enabled) return current;
      if (!enabled) return { ...current, [id]: earlier[id] ?? {} };
      const { [id]: removed, ...rest } = current;
      return rest;
    });
  }

  function toggleLevel(level: string) {
    const turnOff = !disabled.has(level);
    save((grants) => {
      const current = grants[id];
      if (!current) return grants;
      const off = (name: string) => name === "persistent"
        ? !!current.disable_persistent
        : !!current.disabled_reasoning?.includes(name);
      if (off(level) === turnOff || (turnOff && levels.every((v) => v === level || off(v)))) return grants;
      if (level === "persistent")
        return { ...grants, [id]: { ...current, disable_persistent: turnOff } };
      const next = new Set(current.disabled_reasoning);
      if (turnOff) next.add(level);
      else next.delete(level);
      return { ...grants, [id]: { ...current, disabled_reasoning: [...next] } };
    });
  }

  const title = (
    <span className="model-name grow">
      <span title={id}>{label}</span>
      {missing && <span className="muted">Unavailable</span>}
    </span>
  );
  return (
    <div className="model-row">
      <div className="model-line flex">
        {(options || open) && !(controlsPage && open) ? (
          <button
            type="button"
            className="model-details flex grow"
            aria-expanded={controlsPage ? undefined : open}
            aria-label={label + " capabilities"}
            onClick={() => {
              if (!open && unknown && !checking) void check();
              if (controlsPage) controlsPage.open(id);
              else setExpanded(!open);
            }}
          >
            <ChevronRight aria-hidden="true" />
            {title}
          </button>
        ) : (
          <div className="model-static flex grow">{title}</div>
        )}
        <button
          type="button"
          role="switch"
          className="model-switch"
          aria-label={"Allow " + label}
          aria-checked={enabled}
          onClick={toggle}
        />
      </div>
      {open && (
        <div className="model-controls">
          {!options && <span>No configurable capabilities.</span>}
          {options && !enabled && <span>Allow this model to edit its capabilities.</span>}
          {levels.length > 0 && (
            <div className="model-option flex">
              <span className="grow">Reasoning effort</span>
              <div role="group" aria-label="Allowed reasoning levels" className="effort-options flex">
                {levels.map((level) => {
                  const active = !disabled.has(level);
                  const last = active && allowed.length === 1;
                  return (
                    <button
                      type="button"
                      key={level}
                      className="flex"
                      aria-pressed={active}
                      title={
                        last
                          ? "Keep one level or disable the model"
                          : level === default_reasoning
                            ? "Provider default"
                            : undefined
                      }
                      disabled={!enabled || checking || last}
                      onClick={() => toggleLevel(level)}
                    >
                      {active && <Check aria-hidden="true" />}
                      {effortNames[level] ?? level}
                    </button>
                  );
                })}
              </div>
            </div>
          )}
          {checking && <span role="status">Checking capabilities…</span>}
          {failed && (
            <div className="flex">
              Couldn’t check all capabilities.
              <Button onClick={check}>Retry</Button>
            </div>
          )}
        </div>
      )}
    </div>
  );
}
