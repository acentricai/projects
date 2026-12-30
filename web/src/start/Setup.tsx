import { lazy, Suspense, useLayoutEffect, useState, type ReactNode } from "react";
import { useLive } from "../api/useLive.ts";
import { replaceRoute } from "../app/route.ts";
import { ChunkBoundary, Welcome } from "../ui/index.ts";
import { nextStep, readPassed, setupFacts, writePassed, type Passed } from "./steps.ts";

const SetupSteps = lazy(() => import("./SetupSteps.tsx"));

/**
 * Shows the steps of setup until it is done, and then the product. A new
 * installation continues with "Create project". Core creates nothing by itself.
 */
export function Setup({ children }: { children: ReactNode }) {
  // Stays subscribed after setup, because "Create project" chooses its key by it.
  const { value: facts, error } = useLive(setupFacts);
  const [passed, setPassed] = useState(readPassed);
  const [entered, setEntered] = useState(false);
  const step = facts && nextStep(facts, passed);

  // Before anything is painted. A later problem, such as a lost connection to
  // GitHub, does not take the product away from someone who uses it.
  useLayoutEffect(() => {
    if (step !== "done" || entered) return;
    if (!facts?.first_project) replaceRoute({ at: "new-project" });
    setEntered(true);
  }, [step, entered]);

  function pass(what: Passed) {
    const next = [...passed, what];
    writePassed(next);
    setPassed(next);
  }

  if (entered) return children;
  if (step === undefined) return error ? <Welcome title="Can’t reach your core" state="offline" /> : null;
  if (step === "done") return null;
  return (
    <ChunkBoundary full title="Couldn’t open setup">
      <Suspense fallback={null}>
        <SetupSteps step={step} pass={pass} />
      </Suspense>
    </ChunkBoundary>
  );
}
