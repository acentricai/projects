import { Archive, MessageSquare, Orbit, Plus } from "lucide-react";
import { useEffect, useRef } from "react";
import type { Member } from "../api/generated.ts";
import { useLive } from "../api/useLive.ts";
import type { Route } from "../app/route.ts";
import type { Project } from "../data/projects.ts";
import { memberList } from "./members.ts";
import "./sidebar.css";

/** The routes that show a conversation. */
export type ChatRoute = Exclude<Route, { at: "settings" } | { at: "new-project" }>;

const unread = (member?: Member) =>
  member?.unread ? { "data-unread": true, "aria-description": "Unread messages" } : undefined;

/** The part of the sidebar below the project menu: the Manager, then the Members. */
export function Sidebar({ project, route, visible, open }: { project: Project; route: ChatRoute; visible: boolean; open: (route: Route) => void }) {
  const { value: all = [], error } = useLive(memberList(project.id));
  const members = all.filter((member) => member.role !== "manager");
  const selected = route.at === "member" ? route.member : undefined;
  const row = useRef<HTMLButtonElement>(null);
  const shown = visible && members.some(({ id }) => id === selected);
  useEffect(() => {
    if (shown) row.current?.scrollIntoView({ block: "nearest" });
  }, [shown, selected]);

  return (
    <>
      <button
        type="button"
        className="sidebar-tab flex"
        aria-current={route.at === "manager" ? "page" : undefined}
        onClick={() => open({ at: "manager" })}
        {...unread(all.find((member) => member.role === "manager"))}
      >
        <Orbit aria-hidden="true" />
        Manager
      </button>
      <section className="members" aria-labelledby="members-heading">
        <div className="members-heading flex between">
          <h2 id="members-heading">Members</h2>
          <button
            type="button"
            aria-label="New member"
            title="New member"
            aria-current={route.at === "new-member" ? "page" : undefined}
            onClick={() => open({ at: "new-member", project: project.id })}
          >
            <Plus aria-hidden="true" />
          </button>
        </div>
        <ul>
          {members.map((member) => (
            <li key={member.id}>
              <button
                ref={member.id === selected ? row : undefined}
                type="button"
                className="sidebar-tab flex"
                title={member.name}
                aria-current={member.id === selected ? "page" : undefined}
                onClick={() => open({ at: "member", project: project.id, member: member.id })}
                {...unread(member)}
              >
                {member.archived ? <Archive role="img" aria-label="Archived" /> : <MessageSquare aria-hidden="true" />}
                <span className="sidebar-name">{member.name}</span>
              </button>
            </li>
          ))}
        </ul>
        {error && <small role="status">Couldn’t refresh members</small>}
      </section>
    </>
  );
}
