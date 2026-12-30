import { Machines } from "./Machines.tsx";
import { Resources } from "./Resources.tsx";
import { General } from "./General.tsx";
import type { SettingsPage } from "../app/route.ts";
import type { Project } from "../data/projects.ts";
import "../ui/settings.css";

const titles: Record<SettingsPage, string> = {
  general: "Project settings",
  accounts: "Accounts & Models",
  machines: "Machines",
  resources: "Resources",
};

/** One page of settings. last: there is no other project. It is mounted anew for every project and page. */
export function ProjectSettings({ project, page, last }: { project: Project; page: SettingsPage; last: boolean }) {
  if (page === "general") return <General project={project} last={last} />;
  if (page === "machines") return <Machines project={project.id} />;
  if (page === "resources") return <Resources project={project.id} />;
  return (
    <div className="settings-page">
      <h1>{titles[page]}</h1>
    </div>
  );
}
