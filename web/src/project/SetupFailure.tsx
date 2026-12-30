import { useRef, useState } from "react";
import { call, explain } from "../api/client.ts";
import type { ProjectSetup } from "../api/generated.ts";
import { useLiveStore } from "../api/useLive.ts";
import { projectList } from "../data/projects.ts";
import { Button } from "../ui/index.ts";

const steps: Record<string, string> = {
  installer: "The Host installer is unavailable.",
  release: "The Host release is unavailable.",
  probe: "Couldn’t reach the attached computer.",
  allocation: "Couldn’t create the Boat sandbox.",
  power: "Couldn’t start the Boat sandbox.",
  channel: "Couldn’t connect to the Boat sandbox.",
  installation: "Couldn’t install the Host on the sandbox.",
  setup: "The Machine setup script failed.",
};

const reasons: Record<string, string> = {
  dispatch: "The script couldn’t start.",
  timeout: "The script timed out.",
  exited: "The script returned an error.",
  stop: "The script was stopped.",
  output: "The script exceeded the output limit.",
  lost: "The Machine lost track of the script.",
};

// Mounted for one failed setup attempt. A retry of a lost reply must not
// repeat a script that might already have run.
export function SetupFailure({ project, setup, refresh }: {
  project: string;
  setup: ProjectSetup;
  refresh: () => void;
}) {
  const live = useLiveStore();
  const step = setup.problem ?? "";
  const key = useRef<string>(undefined);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  async function retry() {
    setBusy(true);
    setError("");
    try {
      const next = await call("POST /v1/projects/{project}/provision", {
        params: { project },
        key: (key.current ??= crypto.randomUUID()),
        body: { attempt: setup.attempt, use_project_setup: false },
      });
      key.current = undefined;
      live.edit(projectList, (list) => list?.map((row) =>
        row.id === project && row.revision <= next.revision && row.setup?.attempt === setup.attempt ? next : row,
      ));
      refresh();
    } catch (e) {
      setError(explain(e));
      live.refresh(projectList);
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="settings-card settings-row between">
      <div className="setting-label" role="alert">
        Project setup failed
        <p>{steps[step] ?? step} {setup.reason && (reasons[setup.reason] ?? setup.reason)}</p>
        {step === "setup" && <p>Retry runs the same script again.</p>}
        {error && <p className="red">{error}</p>}
      </div>
      <Button busy={busy} onClick={retry}>Retry setup</Button>
    </div>
  );
}
