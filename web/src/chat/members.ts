import { call } from "../api/client.ts";
import type { Member, MemberMachine } from "../api/generated.ts";
import type { Query } from "../api/live.ts";

/** Member gets this field with the types of the machines piece. */
export const machineOf = (member: Member) => (member as Member & { machine?: MemberMachine }).machine;

/** The Manager first, then the newest Members first. */
export const memberList = (project: string): Query<Member[]> => ({
  key: "members/" + project,
  load: (signal) => call("GET /v1/projects/{project}/members", { params: { project }, signal }),
  changedBy: ({ kind }) => kind === "member",
});
