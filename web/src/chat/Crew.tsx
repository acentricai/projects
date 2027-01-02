import { useEffect, useState } from "react";
import type { Member } from "../api/generated.ts";
import { useLive } from "../api/useLive.ts";
import type { Route } from "../app/route.ts";
import type { Project } from "../data/projects.ts";
import { memberList } from "./members.ts";
import { workedAgo } from "./worked.ts";
import "./crew.css";

const works = ({ busy, phase, stop }: Member) => !stop && !!(busy || phase);
const lastActive = ({ last_active }: Member) => (last_active ? Date.parse(last_active) : 0);

/** Everybody who works for the Manager, and when they last worked. */
export function Crew({ project, inert, open }: { project: Project; inert: boolean; open: (route: Route) => void }) {
  const { value: all, error } = useLive(memberList(project.id));
  const [archive, showArchive] = useState(false);
  const [, tick] = useState(0);
  const now = Date.now();
  useEffect(() => {
    const timer = setInterval(() => tick((n) => n + 1), 30_000);
    return () => clearInterval(timer);
  }, []);

  const members = all?.filter(({ role }) => role !== "manager") ?? [];
  const present = members.filter(({ archived }) => !archived);
  const rested = (some: Member[]) => some.sort((a, b) => lastActive(b) - lastActive(a));
  const parts = [
    { name: "Working", members: present.filter(works) },
    { name: "Not working", members: rested(present.filter((member) => !works(member))) },
    { name: "Archived", members: rested(members.filter(({ archived }) => archived)) },
  ];
  return (
    <section className="crew" aria-label="Crew" inert={inert}>
      <div className="crew-column">
        {parts.map(({ name, members }) => {
          if (!members.length) return null;
          const folds = name === "Archived";
          return (
            <section key={name} aria-label={name}>
              <div className="crew-heading flex">
                <h2>{name}</h2>
                <span className="grow">{members.length}</span>
                {folds && (
                  <button type="button" aria-expanded={archive} aria-label={(archive ? "Hide" : "Show") + " archived"} onClick={() => showArchive(!archive)}>
                    {archive ? "Hide" : "Show"}
                  </button>
                )}
              </div>
              {(!folds || archive) && (
                <ul>
                  {members.map((member) => (
                    <li key={member.id}>
                      <button
                        type="button"
                        className="crew-row"
                        title={member.name}
                        onClick={() => open({ at: "member", project: project.id, member: member.id })}
                      >
                        <span className="crew-name">{member.name}</span>{" "}
                        {name !== "Working" && member.last_active && (
                          <time dateTime={member.last_active} title={"Last worked " + new Date(member.last_active).toLocaleString()}>
                            {workedAgo(now - lastActive(member))}
                          </time>
                        )}
                      </button>
                    </li>
                  ))}
                </ul>
              )}
            </section>
          );
        })}
        {all && !members.length && <p>Nobody yet. The Manager hires members when there is work for them.</p>}
        {error && <p role="status">Couldn’t refresh the crew.</p>}
      </div>
    </section>
  );
}
