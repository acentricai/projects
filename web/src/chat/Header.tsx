import { useLive } from "../api/useLive.ts";
import type { Project } from "../data/projects.ts";
import { memberList } from "./members.ts";
import type { HomeRoute } from "./Sidebar.tsx";
import { topicsOf } from "./topics.ts";
import "./header.css";

type Props = { project: Project; route: HomeRoute };

/** Who or what is on screen, in the header. */
export function Title({ project, route }: Props) {
  const { value: members } = useLive(memberList(project.id));
  const names = {
    manager: "Manager",
    crew: "Crew",
    "new-member": "New topic",
    member: route.at === "member" && members?.find(({ id }) => id === route.member)?.name,
  };
  const name = names[route.at];
  return name && <span className="workspace-title" title={route.at === "member" ? name : undefined}>{name}</span>;
}

/** The mark on the button that opens the sidebar, for messages in other conversations. */
export function News({ id, project, route }: Props & { id: string }) {
  const { value: members = [] } = useLive(memberList(project.id));
  const open = route.at === "manager" ? project.manager : route.at === "member" ? route.member : undefined;
  const marked = [...members.filter(({ role }) => role === "manager"), ...topicsOf(members)];
  if (!marked.some((member) => member.unread && member.id !== open)) return null;
  return <span id={id} className="workspace-news" role="img" aria-label="Unread messages" />;
}
