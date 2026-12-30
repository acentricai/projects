import { useRef, useState } from "react";
import * as Dialog from "@radix-ui/react-dialog";
import { Copy } from "lucide-react";
import { call, explain } from "../api/client.ts";
import type { EditProject, Project } from "../api/generated.ts";
import { useLiveStore } from "../api/useLive.ts";
import { replaceRoute } from "../app/route.ts";
import { rememberProject } from "../app/selection.ts";
import { projectList } from "../data/projects.ts";
import { Avatar, AvatarPicker, Button, Input, NameField, SettingRow, useToast } from "../ui/index.ts";
import { TimezonePicker } from "./TimezonePicker.tsx";
import "./general.css";

function ProjectID({ id }: { id: string }) {
  const notify = useToast();
  async function copy() {
    try {
      await navigator.clipboard.writeText(id);
      notify("Project ID copied");
    } catch {
      notify("Couldn’t copy. Select the ID to copy it manually.", true);
    }
  }
  return (
    <div className="project-id flex">
      <code>{id}</code>
      <Button
        kind="ghost"
        size="icon"
        aria-label="Copy project ID"
        onClick={copy}
      >
        <Copy aria-hidden="true" />
      </Button>
    </div>
  );
}

type GeneralProps = { project: Project; last: boolean };

function DeleteProject({ project, last, pending }: GeneralProps & {
  pending: React.RefObject<Promise<void>>;
}) {
  const live = useLiveStore();
  const [open, setOpen] = useState(false);
  const [name, setName] = useState("");
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState("");
  const notify = useToast();

  async function remove() {
    if (name !== project.name || busy) return;
    setBusy(true);
    setProblem("");
    try {
      await pending.current;
      await call("DELETE /v1/projects/{project}", { params: { project: project.id }, body: { name } });
      // Chat also watches this list to drop its drafts.
      live.edit(projectList, (list) => list?.filter((p) => p.id !== project.id));
      rememberProject(live.snapshot(projectList).value?.[0]?.id ?? "");
      replaceRoute({ at: "manager" });
      notify("Project deleted");
    } catch (e) {
      setBusy(false);
      setProblem(explain(e));
      live.refresh(projectList);
    }
  }
  return (
    <Dialog.Root
      open={open}
      onOpenChange={(next) => {
        if (busy) return;
        setName("");
        setProblem("");
        setOpen(next);
      }}
    >
      <Dialog.Trigger asChild>
        <Button className="delete-project">Delete project</Button>
      </Dialog.Trigger>
      <Dialog.Portal>
        <Dialog.Overlay className="ade-scrim">
          <Dialog.Content className="ade-dialog delete-dialog">
            <Dialog.Title>Delete project?</Dialog.Title>
            <Dialog.Description>
              This permanently deletes the project and its conversations. Any
              Boat sandboxes and template it owns will also be deleted.
              {last && " This is your last project."}
            </Dialog.Description>
            <form
              onSubmit={(e) => {
                e.preventDefault();
                void remove();
              }}
            >
              <label htmlFor="confirm-delete">
                Type <strong>{project.name}</strong> to confirm.
              </label>
              <Input
                id="confirm-delete"
                autoComplete="off"
                spellCheck={false}
                value={name}
                readOnly={busy}
                onChange={(e) => setName(e.target.value)}
              />
              {problem && (
                <p className="red" role="alert">
                  {problem}
                </p>
              )}
              <footer className="flex">
                <Dialog.Close asChild>
                  <Button disabled={busy}>Cancel</Button>
                </Dialog.Close>
                <Button
                  type="submit"
                  kind="danger"
                  disabled={name !== project.name}
                  busy={busy}
                >
                  Delete project
                </Button>
              </footer>
            </form>
          </Dialog.Content>
        </Dialog.Overlay>
      </Dialog.Portal>
    </Dialog.Root>
  );
}

export function General(props: GeneralProps) {
  const { project } = props;
  const live = useLiveStore();
  const notify = useToast();
  // Blurring a name can save just before an avatar or timezone click. Only
  // advance beyond what the person saw for our own acknowledged changes.
  const revision = useRef(project.revision);
  const pending = useRef(Promise.resolve());
  async function edit(fields: Omit<EditProject, "revision">) {
    const next = await call("PATCH /v1/projects/{project}", {
      params: { project: project.id },
      body: { ...fields, revision: Math.max(project.revision, revision.current) },
    });
    revision.current = next.revision;
    live.edit(projectList, (list) => list?.map((p) => p.id === next.id && p.revision <= next.revision ? next : p));
    return next;
  }
  function save(confirmation: string, change: () => Promise<unknown>) {
    pending.current = pending.current.then(async () => {
      notify(null);
      try {
        await change();
        notify(confirmation);
      } catch (e) {
        live.refresh(projectList);
        notify(explain(e), true);
      }
    });
  }
  return (
    <div className="settings-page">
      <h1>Project settings</h1>
      <section aria-labelledby="general-heading">
        <h2 id="general-heading">General</h2>
        <div className="settings-card">
          <SettingRow
            name="Project avatar"
            description="Shown in the project switcher."
          >
            <AvatarPicker
              avatar={project.avatar}
              label="Project"
              save={(avatar) =>
                save("Project avatar updated", () => edit({ avatar }))
              }
            >
              <Avatar {...project.avatar} />
            </AvatarPicker>
          </SettingRow>
          <SettingRow name="Project name" htmlFor="project-name">
            <NameField
              id="project-name"
              name={project.name}
              missing="Enter a project name."
              onSave={(name) =>
                save("Project name updated", () =>
                  edit({ name }),
                )
              }
            />
          </SettingRow>
          <SettingRow
            name="Project ID"
            description="Stays the same when you rename the project."
          >
            <ProjectID id={project.id} />
          </SettingRow>
          <SettingRow name="Timezone">
            <TimezonePicker
              value={project.timezone}
              onChange={(timezone) => {
                if (timezone !== project.timezone)
                  save("Timezone updated", () =>
                    edit({ timezone }),
                  );
              }}
            />
          </SettingRow>
        </div>
      </section>
      <section aria-labelledby="danger-heading" className="danger-zone">
        <h2 id="danger-heading">Danger zone</h2>
        <div className="settings-card">
          <SettingRow
            name="Delete project"
            description="Permanently deletes this project and its conversations. This can’t be undone."
          >
            <DeleteProject {...props} pending={pending} />
          </SettingRow>
        </div>
      </section>
    </div>
  );
}
