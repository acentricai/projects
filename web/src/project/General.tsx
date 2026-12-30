import { useState } from "react";
import * as Dialog from "@radix-ui/react-dialog";
import { Copy } from "lucide-react";
import { call, explain } from "../api/client.ts";
import type { EditProject, Project } from "../api/generated.ts";
import { useLiveStore } from "../api/useLive.ts";
import { replaceRoute } from "../app/route.ts";
import { rememberProject } from "../app/selection.ts";
import { projectList } from "../data/projects.ts";
import { useEdits } from "../data/use-edits.ts";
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
    <div className="setting-code flex">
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

function DeleteProject({ project, last, settled }: GeneralProps & {
  settled: () => Promise<void>;
}) {
  const live = useLiveStore();
  const count = project.member_count;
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
      await settled();
      // Core can spend 30 seconds stopping work before the project is deleted.
      await call("DELETE /v1/projects/{project}", {
        params: { project: project.id }, body: { name }, timeout: 45_000,
      });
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
        if (next) live.refresh(projectList);
        setName("");
        setProblem("");
        setOpen(next);
      }}
    >
      <Dialog.Trigger asChild>
        <Button className="danger-button">Delete project</Button>
      </Dialog.Trigger>
      <Dialog.Portal>
        <Dialog.Overlay className="ade-scrim">
          <Dialog.Content className="ade-dialog delete-dialog">
            <Dialog.Title>Delete project?</Dialog.Title>
            <Dialog.Description asChild>
              <div>
                <p>
                  {count === 0 ? (
                    "This permanently deletes the project and its Manager. There are no other members."
                  ) : (
                    <>
                      This permanently deletes the project, its Manager and {count} {count === 1 ? "member" : "members"}.
                      The count includes archived members.
                    </>
                  )}
                </p>
                <p>
                  All conversations, Boat sandboxes and the project template will be deleted.
                  Attached computers will be released, not deleted.
                  {last && " This is your last project."}
                </p>
              </div>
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
                  <span aria-live="polite">{busy ? "Deleting…" : "Delete project"}</span>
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
  const { save, settled } = useEdits(project, (next) => {
    live.edit(projectList, (list) => list?.map((p) => p.id === next.id && p.revision <= next.revision ? next : p));
  });
  const edit = (message: string, change: Omit<EditProject, "revision">) =>
    save(message, ({ revision }) => call("PATCH /v1/projects/{project}", {
      params: { project: project.id }, body: { revision, ...change },
    }));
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
              save={(avatar) => edit("Project avatar updated", { avatar })}
            >
              <Avatar {...project.avatar} />
            </AvatarPicker>
          </SettingRow>
          <SettingRow name="Project name" htmlFor="project-name">
            <NameField
              id="project-name"
              name={project.name}
              missing="Enter a project name."
              onSave={(name) => edit("Project name updated", { name })}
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
                if (timezone !== project.timezone) edit("Timezone updated", { timezone });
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
            description="Permanently deletes this project, its members and their conversations. This can’t be undone."
          >
            <DeleteProject {...props} settled={settled} />
          </SettingRow>
        </div>
      </section>
    </div>
  );
}
