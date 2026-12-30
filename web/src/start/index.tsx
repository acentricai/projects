// The door of web-start: setup and "Create project". The app uses only what
// this file exports.
import { lazy, Suspense } from "react";

export { Setup } from "./Setup.tsx";

const LazyNewProject = lazy(() => import("./NewProject.tsx").then((m) => ({ default: m.NewProject })));

export function NewProject() {
  return (
    <Suspense fallback={null}>
      <LazyNewProject />
    </Suspense>
  );
}
