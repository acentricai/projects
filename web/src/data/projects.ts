// Core has no routes for projects and the owner yet. The people piece adds them.
// Then this file uses call() and the generated types, and nothing else changes.
import { request } from "../api/client.ts";
import type { Query } from "../api/live.ts";
import type { AvatarLook } from "../ui/avatar.tsx";

export type Project = AvatarLook & { id: string; name: string };

export const projectList: Query<Project[]> = {
  key: "projects",
  load: async (signal) =>
    // Projects without a picture or a gradient still look different.
    (await request<Project[]>("GET", "/v1/projects", { signal })).map((p, i) => ({ ...p, gradient: p.gradient ?? i % 6 })),
  changedBy: ({ kind }) => kind === "project",
};
