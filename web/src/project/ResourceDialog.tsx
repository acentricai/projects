import { useRef, useState, type FormEvent } from "react";
import * as Dialog from "@radix-ui/react-dialog";
import { call } from "../api/client.ts";
import type { Resource } from "../api/generated.ts";
import { Button, Input } from "../ui/index.ts";

export type ResourceAction = { trigger: HTMLButtonElement | null } & (
  | { kind: "add"; row?: undefined }
  | { kind: "edit" | "remove"; row: Resource }
);

type Props = {
  project: string;
  action: ResourceAction;
  onClose: () => void;
  onDone: (row: Resource) => void;
  onError: (error: unknown) => string;
};

export function ResourceDialog({
  project,
  action,
  onClose,
  onDone,
  onError,
}: Props) {
  const { row, kind } = action;
  const [name, setName] = useState(row?.name ?? "");
  const [description, setDescription] = useState(row?.description ?? "");
  const [url, setUrl] = useState(row?.url ?? "");
  const [token, setToken] = useState("");
  const [clear, setClear] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const key = useRef<string | undefined>(undefined);
  const removing = kind === "remove";
  const needsTokenChoice =
    row?.has_bearer_token && row.url !== url.trim() && !clear && !token.trim();

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (busy || needsTokenChoice) return;
    setError("");
    setBusy(true);
    try {
      if (kind === "remove") {
        await call("DELETE /v1/projects/{project}/resources/{resource}", {
          params: { project, resource: row.id }, body: { revision: row.revision },
        });
        onDone(row);
      } else {
        const body = {
          name: name.trim(),
          description: description.trim(),
          url: url.trim(),
          bearer_token: clear ? "" : token.trim() || undefined,
        };
        const bytes = (value: string) => new TextEncoder().encode(value).length;
        if (bytes(body.description) > 4096 || bytes(body.url) > 4096 || bytes(body.bearer_token ?? "") > 8192) {
          setError("Use at most 4,096 bytes for the description or URL and 8,192 for the token.");
          setBusy(false);
          return;
        }
        const timeout = 65_000;
        onDone(row
          ? await call("PATCH /v1/projects/{project}/resources/{resource}", {
              params: { project, resource: row.id }, body: { ...body, revision: row.revision }, timeout,
            })
          : await call("POST /v1/projects/{project}/resources", {
              params: { project }, body: { ...body, manager: { use: true, delegate: true } }, key: key.current ??= crypto.randomUUID(), timeout,
            }));
      }
    } catch (e) {
      setError(onError(e));
      setBusy(false);
    }
  }

  return (
    <Dialog.Root
      open
      onOpenChange={(next) => {
        if (!next && !busy) onClose();
      }}
    >
      <Dialog.Portal>
        <Dialog.Overlay className="ade-scrim">
          <Dialog.Content
            className="ade-dialog resource-dialog"
            {...(!removing && { "aria-describedby": undefined })}
            onCloseAutoFocus={(event) => {
              event.preventDefault();
              action.trigger?.focus({ preventScroll: true });
            }}
          >
            <Dialog.Title>
              {removing
                ? "Remove resource?"
                : row
                  ? "Edit resource"
                  : "Add resource"}
            </Dialog.Title>
            <form onSubmit={submit} onChange={() => { key.current = undefined; }}>
              {kind === "remove" ? (
                <Dialog.Description>
                  Removing <strong>{row.name}</strong> disconnects its tools
                  from this project. The server will keep running.
                </Dialog.Description>
              ) : (
                <>
                  <label htmlFor="resource-name">Name</label>
                  <Input
                    id="resource-name"
                    required
                    maxLength={64}
                    autoComplete="off"
                    autoCapitalize="none"
                    spellCheck={false}
                    pattern="[a-z][a-z0-9\-]{0,63}"
                    title="Start with a lowercase letter. Use lowercase letters, numbers and hyphens."
                    placeholder="team-docs"
                    value={name}
                    readOnly={busy}
                    onChange={(e) => setName(e.target.value)}
                  />
                  <label htmlFor="resource-url">Server URL</label>
                  <Input
                    id="resource-url"
                    type="url"
                    required
                    maxLength={4096}
                    placeholder="https://example.com"
                    autoComplete="off"
                    spellCheck={false}
                    value={url}
                    readOnly={busy}
                    onChange={(e) => setUrl(e.target.value)}
                  />
                  <div className="flex between resource-token-label">
                    <label htmlFor="resource-token">Bearer token</label>
                    {row?.has_bearer_token ? (
                      <button
                        type="button"
                        className="secondary"
                        disabled={busy}
                        onClick={() => {
                          setClear(!clear);
                          setToken("");
                        }}
                      >
                        {clear ? "Keep token" : "Remove token"}
                      </button>
                    ) : (
                      <small>Optional</small>
                    )}
                  </div>
                  <Input
                    type="password"
                    id="resource-token"
                    autoComplete="new-password"
                    maxLength={8192}
                    spellCheck={false}
                    placeholder={
                      clear
                        ? "Token will be removed"
                        : row?.has_bearer_token
                          ? "Leave blank to keep the current token"
                          : "Enter token"
                    }
                    value={token}
                    disabled={clear}
                    readOnly={busy}
                    onChange={(e) => setToken(e.target.value)}
                  />
                  {needsTokenChoice && (
                    <p role="status">
                      Enter a new token or remove the saved one to change
                      the URL.
                    </p>
                  )}
                  <label
                    htmlFor="resource-description"
                    className="flex between"
                  >
                    Description <small>Optional</small>
                  </label>
                  <textarea
                    id="resource-description"
                    aria-label="Description"
                    className="ade-input"
                    rows={3}
                    maxLength={4096}
                    placeholder="What does this resource do?"
                    value={description}
                    readOnly={busy}
                    onChange={(e) => setDescription(e.target.value)}
                  />
                </>
              )}
              {error && (
                <p className="red" role="alert">
                  {error}
                </p>
              )}
              <footer className="flex">
                <Dialog.Close asChild>
                  <Button disabled={busy}>Cancel</Button>
                </Dialog.Close>
                <Button
                  type="submit"
                  kind={removing ? "danger" : "primary"}
                  busy={busy}
                  disabled={needsTokenChoice}
                >
                  {removing
                    ? "Remove resource"
                    : row
                      ? "Save changes"
                      : "Add resource"}
                </Button>
              </footer>
            </form>
          </Dialog.Content>
        </Dialog.Overlay>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
