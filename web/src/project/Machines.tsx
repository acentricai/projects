import { lazy, Suspense, useEffect, useRef, useState } from "react";
import { Terminal } from "lucide-react";
import { call, CallError } from "../api/client.ts";
import { BoatMark, Button, ChunkBoundary, SettingPicker, useToast } from "../ui/index.ts";
import { TemplateSettings } from "./TemplateSettings.tsx";
import { sizes } from "./sizes.ts";
import { useScript } from "./useScript.ts";
import "./machines.css";

const ScriptEditor = lazy(() =>
  import("./ScriptEditor.tsx").then((m) => ({ default: m.ScriptEditor })),
);

export function Machines({ project }: { project: string }) {
  const { view, problem, pending, reload, script, setDraft, enqueue } = useScript({
    key: `projects/${project}/machines`,
    load: (signal) => call("GET /v1/projects/{project}/machines", { params: { project }, signal }),
    changedBy: ({ kind }) => kind === "project",
  });
  const [preview, setPreview] = useState<string>();
  const size = preview ?? view?.size;
  const notify = useToast();

  // Remount the picker on a size change so a choice started on the old
  // size cannot silently adopt another tab's revision. Announce remote
  // changes only; a local save already has its own confirmation.
  const acknowledged = useRef(view?.size);
  useEffect(() => {
    if (pending || !view) return;
    if (acknowledged.current && acknowledged.current !== view.size) {
      const label = sizes.find((s) => s.id === view.size)?.label ?? view.size;
      notify(`Machine size changed elsewhere to ${label}.`, true);
    }
    acknowledged.current = view.size;
  }, [view, pending, notify]);

  // A script blur and a picker selection can arrive together. Each save
  // uses the revision acknowledged by the preceding one.
  function save(field: "size" | "script", value: string) {
    enqueue(field, async (before) => {
      try {
        if (value === before[field]) return field === "script" ? before : undefined;
        if (field === "script" && (value.includes("\0") || new TextEncoder().encode(value).length > 1 << 20)) {
          throw new CallError("invalid", "Machine setup scripts must be at most 1 MiB and contain no null characters.");
        }
        const { revision } = await call("PATCH /v1/projects/{project}/machines", {
          params: { project }, body: { revision: before.revision, [field]: value },
        });
        if (field === "size") acknowledged.current = value;
        notify(field === "size" ? "Machine size updated" : "Machine setup script updated");
        return { ...before, [field]: value, revision };
      } finally {
        if (field === "size") setPreview((latest) => latest === value ? undefined : latest);
      }
    });
  }

  return (
    <div className="settings-page machines-page">
      <h1>Machines</h1>
      {problem && (
        <div className="settings-card settings-row between" role="alert">
          <span>{problem}</span>
          <Button disabled={pending > 0} onClick={reload}>{view ? "Reload settings" : "Retry"}</Button>
        </div>
      )}
      {!view && !problem && <div role="status" className="secondary">Loading settings…</div>}
      {view && (
        <section aria-labelledby="configuration-heading">
          <div className="flex between">
            <h2 id="configuration-heading">Configuration</h2>
            <span className="machine-detail flex"><BoatMark size={16} />Boat</span>
          </div>
          <div className="settings-card">
            <SettingPicker
              key={view.size}
              name="Machine size"
              description={sizes.find((s) => s.id === size)?.detail}
              value={size ?? view.size}
              options={sizes}
              onChange={(next) => {
                setPreview(next);
                save("size", next);
              }}
            />
          </div>
        </section>
      )}
      <TemplateSettings project={project} editor={ScriptEditor} />
      {view && (
        <section aria-labelledby="setup-heading">
          <div className="flex between">
            <h2 id="setup-heading">Machine setup script</h2>
            <span className="machine-detail flex"><Terminal aria-hidden="true" />Bash</span>
          </div>
          <ChunkBoundary title="Couldn’t open the script">
            <Suspense fallback={<div className="settings-card script-editor" />}>
              <ScriptEditor value={script} onChange={setDraft} save={() => { if (pending || script !== view.script) save("script", script); }} />
            </Suspense>
          </ChunkBoundary>
        </section>
      )}
    </div>
  );
}
