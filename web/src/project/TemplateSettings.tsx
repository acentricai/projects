import { Suspense, useEffect, useRef, useState } from "react";
import * as Dialog from "@radix-ui/react-dialog";
import { Layers, ScrollText } from "lucide-react";
import { call } from "../api/client.ts";
import type { EditTemplate } from "../api/generated.ts";
import { useScript } from "./useScript.ts";
import { Button, ChunkBoundary, useToast } from "../ui/index.ts";

const phases: Record<string, string> = {
  idle: "Boat default",
  queued: "Queued…",
  building: "Building…",
  saving: "Saving snapshot…",
  cleaning: "Cleaning up…",
  clearing: "Resetting…",
  ready: "Ready",
  failed: "Failed",
};

export function TemplateSettings({
  project,
  editor: Editor,
}: {
  project: string;
  editor: React.LazyExoticComponent<typeof import("./ScriptEditor.tsx").ScriptEditor>;
}) {
  const notify = useToast();
  const { view, problem, pending, reload, script: draft, setDraft, enqueue } = useScript({
    key: `projects/${project}/template`,
    load: (signal) => call("GET /v1/projects/{project}/template", { params: { project }, signal }),
    changedBy: ({ kind }) => kind === "project",
  });
  const [logs, setLogs] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const attempt = useRef<{ body: EditTemplate; key: string } | undefined>(undefined);
  const wasBusy = useRef(false);
  useEffect(() => {
    if (!view) return;
    if (wasBusy.current && !view.busy) {
      if (view.error) notify(view.error, true);
      else notify(view.active ? "Template built" : "Template reset");
    }
    wasBusy.current = view.busy;
  }, [view, notify]);

  function change(action: "update" | "build" | "clear") {
    if (action === "update" && !pending && draft === view?.script) return;
    if (action !== "update") {
      if (!pending && draft !== view?.script) change("update");
      setSubmitting(true);
      setLogs(false);
    }
    // Clicking Build fires blur first. Require the exact acknowledged
    // draft, so a failed blur never builds an earlier script.
    enqueue(action, async (before) => {
      try {
        if (before.busy) return;
        if (action === "update" && draft === before.script) return before;
        if (action !== "update" && draft !== before.script) return;
        const body: EditTemplate = { revision: before.revision, action };
        if (action === "update") body.script = draft;
        const last = attempt.current?.body;
        if (last?.revision !== body.revision || last.action !== action || last.script !== body.script) {
          attempt.current = { body, key: crypto.randomUUID() };
        }
        const next = await call("POST /v1/projects/{project}/template", {
          params: { project }, body, key: attempt.current!.key,
        });
        attempt.current = undefined;
        if (action === "update") notify("Template script updated");
        if (action === "clear" && !next.busy) notify("Template reset");
        return next;
      } finally {
        if (action !== "update") setSubmitting(false);
      }
    });
  }
  const locked = submitting || view?.busy;
  const status = view?.busy
    ? phases[view.state]
    : view?.active
      ? "Project template"
      : "Boat default";
  const built =
    view?.built_at &&
    new Date(view.built_at).toLocaleString(undefined, {
      dateStyle: "medium",
      timeStyle: "short",
    });
  return (
    <section aria-labelledby="template-heading" className="template-settings">
      <div className="flex between">
        <h2 id="template-heading">Template</h2>
        {view && (
          <span role="status" className="machine-detail flex">
            <Layers size={14} />
            {status}
          </span>
        )}
      </div>
      {problem && (
        <div className="settings-card settings-row between" role="alert">
          <span>{problem}</span>
          <Button disabled={pending > 0} onClick={reload}>{view ? "Reload template" : "Retry"}</Button>
        </div>
      )}
      <div className="settings-card template-panel">
        {view && (
          <ChunkBoundary title="Couldn’t open the script">
            <Suspense fallback={<div className="script-editor" />}>
              <Editor
                label="Template build script"
                placeholder="# Build on a fresh Boat VM"
                value={draft}
                readOnly={locked}
                onChange={setDraft}
                save={() => change("update")}
              />
            </Suspense>
          </ChunkBoundary>
        )}
        {!view && <div className="script-editor" />}
        {view && (
          <>
            <div className="settings-row between">
              <div className="setting-label">
                {view.error ? (
                  <span className="red" role="alert">
                    {view.error}
                  </span>
                ) : view.busy ? (
                  "Existing Machines keep their disks."
                ) : view.changed || draft !== view.script ? (
                  "Unbuilt changes"
                ) : built ? (
                  "Last built " + built
                ) : (
                  "Build once for new sandboxes"
                )}
                <p>Builds use Boat compute and have GitHub access.</p>
              </div>
              <div className="flex template-actions">
                {(view.started_at || view.logs) && (
                  <Button
                    kind="ghost"
                    size="small"
                    aria-expanded={logs}
                    onClick={() => setLogs(!logs)}
                  >
                    <ScrollText />
                    {logs ? "Hide logs" : "Logs"}
                  </Button>
                )}
                {/* Close confirmation if a live update replaces the visible script. */}
                {(view.active || draft || view.error) && (
                  <Dialog.Root key={draft}>
                    <Dialog.Trigger asChild>
                      <Button size="small" disabled={locked}>
                        Reset
                      </Button>
                    </Dialog.Trigger>
                    <Dialog.Portal>
                      <Dialog.Overlay className="ade-scrim">
                        <Dialog.Content className="ade-dialog delete-dialog">
                          <Dialog.Title>Reset template?</Dialog.Title>
                          <Dialog.Description>
                            Delete the saved snapshot and build script for this
                            project. New sandboxes will use the Boat default.
                            Existing Machines and the setup script stay
                            unchanged.
                          </Dialog.Description>
                          <footer className="flex">
                            <Dialog.Close asChild>
                              <Button>Cancel</Button>
                            </Dialog.Close>
                            <Dialog.Close asChild>
                              <Button
                                kind="danger"
                                disabled={locked}
                                onClick={() => change("clear")}
                              >
                                Reset template
                              </Button>
                            </Dialog.Close>
                          </footer>
                        </Dialog.Content>
                      </Dialog.Overlay>
                    </Dialog.Portal>
                  </Dialog.Root>
                )}
                <Button
                  size="small"
                  disabled={locked || !draft.trim()}
                  busy={view.busy && view.state !== "clearing"}
                  onClick={() => change("build")}
                >
                  {view.active ? "Rebuild" : "Build"}
                </Button>
              </div>
            </div>
            {logs && (
              <pre className="template-log" aria-label="Template build logs">
                {view.logs || "No output yet."}
              </pre>
            )}
          </>
        )}
      </div>
    </section>
  );
}
