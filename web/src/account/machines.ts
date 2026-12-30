import { call } from "../api/client.ts";
import type { MachineLink, PersonalMachine } from "../api/generated.ts";
import type { Query } from "../api/live.ts";

/** The owner's own computers. */
export const personalMachines: Query<PersonalMachine[]> = {
  key: "personal-machines",
  load: (signal) => call("GET /v1/personal-machines", { signal }),
  // A project that starts or stops using one changes it too.
  changedBy: ({ kind }) => kind === "machine" || kind === "project",
};

/** The install command that this browser can still use, if any. */
export const machineLinks: Query<MachineLink[]> = {
  key: "machine-links",
  load: (signal) => call("GET /v1/machine-links", { signal }),
  changedBy: ({ kind }) => kind === "machine",
};

const systems: Record<string, string> = { darwin: "macOS", linux: "Linux" };
const processors: Record<string, string> = { amd64: "x64", arm64: "ARM64" };

/** One line about a computer. project is the name of the one that uses it. */
export function machineDetails(m: PersonalMachine, project?: string) {
  return [
    systems[m.os] ?? m.os,
    processors[m.arch] ?? m.arch,
    project ? "Used by " + project : m.project || (m.online && !m.available) ? "In use" : "",
  ]
    .filter(Boolean)
    .join(" · ");
}
