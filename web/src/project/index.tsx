// The door of web-project: the settings of a project. The frame uses only what
// this file exports. Until that piece lands, it is a placeholder.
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
export function ProjectSettings({ page }: { project: Project; page: SettingsPage; last: boolean }) {
  return (
    <div className="settings-page">
      <h1>{titles[page]}</h1>
    </div>
  );
}
