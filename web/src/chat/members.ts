import { call } from "../api/client.ts";
import type { Member } from "../api/generated.ts";
import type { Query } from "../api/live.ts";

/** The Manager first, then the newest Members first. */
export const memberList = (project: string): Query<Member[]> => ({
  key: "members/" + project,
  load: (signal) => call("GET /v1/projects/{project}/members", { params: { project }, signal }),
  changedBy: ({ kind, project: p }) => kind === "member" && (!p || p === project),
  coalesce: 250,
});
