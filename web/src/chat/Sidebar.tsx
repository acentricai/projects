import { MessageSquare, Orbit, Plus, Users, X } from "lucide-react";
import { useEffect, useRef } from "react";
import { call, explain } from "../api/client.ts";
import type { Member } from "../api/generated.ts";
import { useLive, useLiveStore } from "../api/useLive.ts";
import type { Route } from "../app/route.ts";
import type { Project } from "../data/projects.ts";
import { useToast } from "../ui/index.ts";
import { memberList } from "./members.ts";
import { topicsOf } from "./topics.ts";
import "./sidebar.css";

/** The routes with this sidebar. */
export type HomeRoute = Exclude<Route, { at: "settings" } | { at: "new-project" }>;
/** The routes that show a conversation. */
export type ChatRoute = Exclude<HomeRoute, { at: "crew" }>;

const unread = (member?: Member) =>
  member?.unread ? { "data-unread": true, "aria-description": "Unread messages" } : undefined;
const current = (is: boolean) => (is ? "page" : undefined);

/** The part of the sidebar below the project menu: the Manager, the crew, and the members that the person works with. */
export function Sidebar({ project, route, visible, open }: { project: Project; route: HomeRoute; visible: boolean; open: (route: Route) => void }) {
  const live = useLiveStore();
  const notify = useToast();
  const { value: all, error } = useLive(memberList(project.id));
  const topics = topicsOf(all ?? []);
  const selected = route.at === "member" ? route.member : undefined;
  const listed = topics.some(({ id }) => id === selected);
  const row = useRef<HTMLButtonElement>(null);
  const crew = useRef<HTMLButtonElement>(null);
  const shown = visible && listed;
  useEffect(() => {
    if (shown) row.current?.scrollIntoView({ block: "nearest" });
  }, [shown, selected]);

  const isNew = route.at === "new-member";
  const create = () => open({ at: "new-member", project: project.id });

  async function remove({ id }: Member, button: HTMLButtonElement) {
    if (id === selected) open({ at: "manager" });
    try {
      await call("DELETE /v1/projects/{project}/members/{member}/topic", { params: { project: project.id, member: id } });
    } catch (error) {
      live.refresh(memberList(project.id));
      return notify(explain(error, { not_found: "This member no longer exists." }), true);
    }
    // Whoever uses the keyboard stays in the list.
    if (document.activeElement === button) {
      const item = button.closest("li");
      const next = (item?.nextElementSibling ?? item?.previousElementSibling)?.querySelector("button");
      (next ?? crew.current)?.focus();
    }
    live.edit(memberList(project.id), (all) => all?.map((member) => (member.id === id ? { ...member, topic_since: undefined } : member)));
  }

  return (
    <nav className="places" aria-label="Project">
      <button
        type="button"
        className="sidebar-tab flex"
        aria-current={current(route.at === "manager")}
        onClick={() => open({ at: "manager" })}
        {...unread(all?.find((member) => member.role === "manager"))}
      >
        <Orbit aria-hidden="true" />
        Manager
      </button>
      <button
        ref={crew}
        type="button"
        className="sidebar-tab flex"
        aria-current={current(route.at === "crew" || (!!selected && !!all && !listed))}
        onClick={() => open({ at: "crew", project: project.id })}
      >
        <Users aria-hidden="true" />
        Crew
      </button>
      {!topics.length && (all || error) && (
        <button type="button" className="sidebar-tab flex" aria-current={current(isNew)} onClick={create}>
          <Plus aria-hidden="true" />
          New topic
        </button>
      )}
      {!!topics.length && (
        <section className="topics" aria-labelledby="topics-heading">
          <div className="topics-heading flex between">
            <h2 id="topics-heading">Your topics</h2>
            <button type="button" aria-label="New topic" title="New topic" aria-current={current(isNew)} onClick={create}>
              <Plus aria-hidden="true" />
            </button>
          </div>
          <ul>
            {topics.map((member) => (
              <li key={member.id}>
                <button
                  ref={member.id === selected ? row : undefined}
                  type="button"
                  className="sidebar-tab flex"
                  title={member.name}
                  aria-current={current(member.id === selected)}
                  onClick={() => open({ at: "member", project: project.id, member: member.id })}
                  {...unread(member)}
                >
                  <MessageSquare aria-hidden="true" />
                  <span className="sidebar-name">{member.name}</span>
                </button>
                <button
                  type="button"
                  className="topic-remove"
                  aria-label={`Remove ${member.name} from your topics`}
                  title="Remove from your topics"
                  onClick={(e) => void remove(member, e.currentTarget)}
                >
                  <X aria-hidden="true" />
                </button>
              </li>
            ))}
          </ul>
        </section>
      )}
      {error && <small role="status">Couldn’t refresh your topics</small>}
    </nav>
  );
}
