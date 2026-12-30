import { ArrowLeft, Blocks, Layers, Server, Settings } from "lucide-react";
import { settingsPages, type Route, type SettingsPage } from "./route.ts";

const tabs = {
  general: { name: "General", Icon: Settings },
  accounts: { name: "Accounts & Models", Icon: Layers },
  machines: { name: "Machines", Icon: Server },
  resources: { name: "Resources", Icon: Blocks },
};

/** What the sidebar shows in the settings of a project. Without a page there is no project. */
export function SettingsTabs({ page, open }: { page?: SettingsPage; open: (route: Route) => void }) {
  return (
    <>
      <button type="button" className="sidebar-tab flex" onClick={() => open({ at: "manager" })}>
        <ArrowLeft aria-hidden="true" />
        Back to dashboard
      </button>
      {page && (
        <nav className="settings-tabs" aria-label="Project settings">
          {settingsPages.map((id) => {
            const { name, Icon } = tabs[id];
            return (
              <button
                key={id}
                type="button"
                className="sidebar-tab flex"
                aria-current={page === id ? "page" : undefined}
                onClick={() => open({ at: "settings", page: id })}
              >
                <Icon aria-hidden="true" />
                {name}
              </button>
            );
          })}
        </nav>
      )}
    </>
  );
}
