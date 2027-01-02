import type { Member } from "../api/generated.ts";

/** The members on the person's list. The oldest comes first, so each keeps its place. */
export const topicsOf = (members: Member[]) =>
  members
    .filter(({ role, topic_since }) => role !== "manager" && topic_since)
    .reverse() // At the same time, the one that was created first.
    .sort((a, b) => Date.parse(a.topic_since!) - Date.parse(b.topic_since!));
