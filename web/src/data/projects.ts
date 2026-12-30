import { call } from "../api/client.ts";
import type { Project } from "../api/generated.ts";
import type { Query } from "../api/live.ts";

export type { Project };

export const projectList: Query<Project[]> = {
  key: "projects",
  load: (signal) => call("GET /v1/projects", { signal }),
  changedBy: ({ kind }) => kind === "project",
};
