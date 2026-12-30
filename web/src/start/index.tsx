// The door of web-start: setup and "Create project". The app uses only what
// this file exports.
import { lazy, Suspense } from "react";
import { leaveNewProject } from "../app/route.ts";
import { ChunkBoundary } from "../ui/index.ts";

export { Setup } from "./Setup.tsx";

const LazyNewProject = lazy(() => import("./NewProject.tsx").then((m) => ({ default: m.NewProject })));

export function NewProject() {
  return (
    <ChunkBoundary full escape title="Couldn’t open Create project" backLabel="Back" onBack={leaveNewProject}>
      <Suspense fallback={null}>
        <LazyNewProject />
      </Suspense>
    </ChunkBoundary>
  );
}
