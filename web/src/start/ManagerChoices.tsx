import { LockKeyhole } from "lucide-react";
import { machineDetails } from "../account/machines.ts";
import type { PersonalMachine } from "../api/generated.ts";
import { useLive } from "../api/useLive.ts";
import { projectList } from "../data/projects.ts";
import { sizes } from "../project/sizes.ts";
import { Button, SettingPicker } from "../ui/index.ts";
import { accountLabel, modelName } from "../ui/providers.ts";
import { ConnectMachine } from "./ConnectMachine.tsx";
import type { ModelAccess } from "./useModelAccess.ts";

/** machine is empty for a new Boat sandbox of the given size. */
export type Place = { machine: string; size: string };

type Props = {
  access: ModelAccess;
  busy: boolean;
  place: Place;
  setPlace: (place: Place) => void;
  machines: { value?: PersonalMachine[]; failed: boolean; refresh: () => void };
  /** The chosen Machine cannot be used now. */
  unavailable: boolean;
};

/** The Manager's account, model and Machine. */
export function ManagerChoices({ access, busy, place, setPlace, machines, unavailable }: Props) {
  const { value: projects } = useLive(projectList);
  const { enabled, account, models = [], model } = access.manager;
  if (!account || !model) return null;
  return (
    <div className="setup-fields">
      <div className="settings-card" inert={busy}>
        <SettingPicker
          name="Account"
          value={account.id}
          options={enabled.map((a) => ({ id: a.id, label: accountLabel(a) + " · " + (a.email || a.id) }))}
          onChange={(id) => access.choose({ account: id })}
        />
        <SettingPicker
          name="Model"
          value={model.id}
          options={models.map((m) => ({ id: m.id, label: modelName(m) }))}
          onChange={(id) => access.choose({ account: account.id, model: id })}
        />
      </div>
      <div className="settings-card" inert={busy}>
        <SettingPicker
          name="Machine"
          value={place.machine || "boat"}
          placeholder="Unavailable machine"
          options={[
            { id: "boat", label: "Boat sandbox" },
            ...(machines.value ?? []).map((m) => ({
              id: m.id,
              label: m.name,
              detail:
                machineDetails(m, projects?.find(({ id }) => id === m.project)?.name) + (m.online ? "" : " · Offline"),
              disabled: !m.available || machines.failed,
            })),
          ]}
          onChange={(id) => setPlace({ ...place, machine: id === "boat" ? "" : id })}
        />
        {!place.machine && (
          <SettingPicker
            name="Machine size"
            description={sizes.find(({ id }) => id === place.size)?.detail}
            value={place.size}
            options={sizes}
            onChange={(size) => setPlace({ ...place, size })}
          />
        )}
      </div>
      {machines.failed ? (
        <div className="flex between secondary">
          Couldn’t load personal machines.
          <Button onClick={machines.refresh}>Retry</Button>
        </div>
      ) : unavailable ? (
        <div className="red" role="status">
          This machine is unavailable. Reconnect it or choose another machine.
        </div>
      ) : (
        machines.value && (
          <ConnectMachine
            machines={machines.value}
            disabled={busy}
            connected={(machine) => setPlace({ ...place, machine })}
          />
        )
      )}
      <div className="setup-note flex secondary">
        <LockKeyhole aria-hidden="true" />
        <span>
          {place.machine
            ? "The manager stays on this machine. Each member gets a fresh Boat sandbox."
            : "Machine and size are fixed. Boat charges apply."}
        </span>
      </div>
    </div>
  );
}
