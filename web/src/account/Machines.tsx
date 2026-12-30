import { Laptop, Plus } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { call } from "../api/client.ts";
import type { MachineLink } from "../api/generated.ts";
import { useLive, useLiveStore } from "../api/useLive.ts";
import { projectList } from "../data/projects.ts";
import { Button, useToast } from "../ui/index.ts";
import { machineDetails, machineLinks, personalMachines } from "./machines.ts";
import { clock, Secret } from "./Secret.tsx";
import { useAction } from "./use-action.ts";

/** The owner's own computers, and a command to connect one more. */
export function Machines() {
  const live = useLiveStore();
  const notify = useToast();
  const { value: machines, error } = useLive(personalMachines);
  const { value: links } = useLive(machineLinks);
  const { value: projects } = useLive(projectList);
  const { busy, run } = useAction(personalMachines, machineLinks);
  const [confirming, setConfirming] = useState<string>();
  const arrived = ({ id }: MachineLink) => !!machines?.some((m) => m.id === id);
  const link = links?.find((l) => !arrived(l));

  /** The command that someone may be running now. */
  const offered = useRef<MachineLink>(undefined);
  useEffect(() => {
    if (link) offered.current = link;
    const last = offered.current;
    if (!last || !machines || !links) return;
    if (arrived(last)) notify("Machine connected");
    else if (link || Date.now() < Date.parse(last.expires_at)) return;
    else notify("The command expired. Connect again to get a new one.", true);
    offered.current = undefined;
  }, [links, machines]);

  // Core decides when the command expires, even if the clock here is wrong.
  const expires = link && Date.parse(link.expires_at);
  useEffect(() => {
    if (!expires) return;
    const timer = setTimeout(() => live.refresh(machineLinks), Math.max(0, expires - Date.now()) + 1000);
    return () => clearTimeout(timer);
  }, [expires]);

  async function cancel({ id }: MachineLink) {
    if (await run(() => call("DELETE /v1/machine-links/{link}", { params: { link: id } }))) offered.current = undefined;
  }
  async function disconnect(machine: string) {
    const words = { busy: "This machine is in use. Try again later.", conflict: "This machine is in use. Try again later." };
    if (!(await run(() => call("DELETE /v1/personal-machines/{machine}", { params: { machine } }), words))) return;
    setConfirming(undefined);
    notify("Machine disconnected");
  }

  return (
    <section aria-labelledby="machines-heading">
      <div className="flex between">
        <h2 id="machines-heading">Personal machines</h2>
        {!link && (
          <Button
            disabled={busy || !links}
            onClick={() =>
              void run(() => call("POST /v1/machine-links", { key: crypto.randomUUID() }), {
                unavailable: "Core can’t connect personal machines yet.",
              })
            }
          >
            <Plus aria-hidden="true" />
            Connect machine
          </Button>
        )}
      </div>
      <div className="settings-card">
        {link && (
          <Secret
            key={link.id}
            title="Run in Terminal on macOS or Linux"
            description={`This installs a background service and gives Core shell and file access as the current user. The command works once and expires at ${clock(link.expires_at)}.`}
            cancelLabel="Cancel"
            busy={busy}
            cancel={() => void cancel(link)}
            secret={{
              name: "command",
              value: link.command,
              hidden: "curl -fsS •••••••• | sh",
              copies: [{ name: "command", value: link.command }],
            }}
          />
        )}
        {!machines ? (
          <div className="settings-row muted" role="status">
            {error ? "Couldn’t load machines." : "Loading machines…"}
          </div>
        ) : (
          !link &&
          !machines.length && (
            <div className="settings-row secondary">
              Connect a Mac or Linux computer to run the manager for a new project.
            </div>
          )
        )}
        {machines?.map((m) => {
          const asking = confirming === m.id && !m.project;
          return (
            <div key={m.id} className="settings-row device-row personal-machine">
              <div className="flex grow">
                <Laptop className="muted" aria-hidden="true" />
                <div className="setting-label grow">
                  <span>{m.name}</span>
                  <p>
                    {asking
                      ? "Disconnect from Core? The local service and files will remain on this machine."
                      : machineDetails(m, projects?.find(({ id }) => id === m.project)?.name)}
                  </p>
                </div>
              </div>
              {!asking && (
                <span className="machine-presence" data-online={m.online || undefined}>
                  {m.online ? "Online" : "Offline"}
                </span>
              )}
              {!m.project && (
                <div className="flex">
                  {asking && (
                    <Button kind="ghost" disabled={busy} onClick={() => setConfirming(undefined)}>
                      Cancel
                    </Button>
                  )}
                  <Button
                    className={asking ? "red" : undefined}
                    disabled={busy}
                    onClick={() => (asking ? void disconnect(m.id) : setConfirming(m.id))}
                  >
                    Disconnect
                  </Button>
                </div>
              )}
            </div>
          );
        })}
      </div>
    </section>
  );
}
