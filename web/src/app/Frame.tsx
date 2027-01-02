import { PanelLeft } from "lucide-react";
import { lazy, Suspense, useEffect, useRef, useState } from "react";
import type { AccountPage } from "../account/index.tsx";
import { useLive } from "../api/useLive.ts";
import { Chat, Crew, News, Sidebar, Title } from "../chat/index.tsx";
import { projectList } from "../data/projects.ts";
import { Panes } from "../pane/index.tsx";

const AccountSettings = lazy(() => import("../account/index.tsx").then((m) => ({ default: m.AccountSettings })));
const ProjectSettings = lazy(() => import("../project/index.tsx").then((m) => ({ default: m.ProjectSettings })));
import { NewProject } from "../start/index.tsx";
import { Button, ChunkBoundary } from "../ui/index.ts";
import "./frame.css";
import { ProfileMenu } from "./ProfileMenu.tsx";
import { ProjectMenu } from "./ProjectMenu.tsx";
import { navigate, parseRoute, replaceRoute, usePath, type Route } from "./route.ts";
import { currentProject, rememberProject, useRememberedProject } from "./selection.ts";
import { SettingsTabs } from "./SettingsTabs.tsx";
import { useLogout } from "./useLogout.ts";

const narrow = window.matchMedia("(max-width: 700px)");

/** The sidebar and the current screen beside it. */
export function Frame({ onExit }: { onExit: () => void }) {
  const path = usePath();
  const route = parseRoute(path);
  const remembered = useRememberedProject();
  const { value: projects } = useLive(projectList);
  const current = currentProject(projects ?? [], route, remembered);
  // Without its project, the address of a member means nothing.
  const lost = !!projects && ("project" in route ? route.project !== current?.id : path.startsWith("/projects/"));

  useEffect(() => {
    if (lost) replaceRoute({ at: "manager" });
    else if (current && "project" in route && current.id !== remembered) rememberProject(current.id);
  }, [lost, path, current?.id, remembered]);

  const [mobile, setMobile] = useState(narrow.matches);
  const [desktopOpen, setDesktopOpen] = useState(true);
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [accountOpen, setAccountOpen] = useState(false);
  const [accountLoaded, setAccountLoaded] = useState(false);
  const [accountPage, setAccountPage] = useState<AccountPage>("general");
  const { leaving, leave } = useLogout(onExit);
  const sidebarOpen = mobile ? drawerOpen : desktopOpen;
  const toggle = useRef<HTMLButtonElement>(null);
  const profile = useRef<HTMLButtonElement>(null);

  useEffect(() => {
    function resize() {
      setMobile(narrow.matches);
      setDrawerOpen(false);
    }
    narrow.addEventListener("change", resize);
    return () => narrow.removeEventListener("change", resize);
  }, []);

  function dismissDrawer() {
    setDrawerOpen(false);
    toggle.current?.focus({ preventScroll: true });
  }

  useEffect(() => {
    if (!drawerOpen || accountOpen) return;
    function escape(event: KeyboardEvent) {
      if (event.key === "Escape" && !event.defaultPrevented) dismissDrawer();
    }
    document.addEventListener("keydown", escape);
    return () => document.removeEventListener("keydown", escape);
  }, [drawerOpen, accountOpen]);

  function openAccount(page: AccountPage) {
    setAccountPage(page);
    setAccountLoaded(true);
    setAccountOpen(true);
  }

  function open(to: Route) {
    navigate(to);
    if (mobile) dismissDrawer();
  }

  function choose(id: string) {
    rememberProject(id);
    if ("project" in route && id !== current?.id) open({ at: "manager" });
    else if (mobile) dismissDrawer();
  }

  if (route.at === "new-project") return <NewProject />;

  const settings = route.at === "settings";
  const blocked = drawerOpen || accountOpen;
  return (
    <div className="home" data-mobile={mobile || undefined} data-settings={settings || undefined}>
      <aside id="sidebar" key={mobile ? "drawer" : "sidebar"} aria-label="Left sidebar" inert={!sidebarOpen}>
        {projects && <ProjectMenu projects={projects} current={current} choose={choose} open={open} />}
        {!settings && current && (
          <Sidebar key={current.id} project={current} route={route} visible={sidebarOpen} open={open} />
        )}
        {settings && <SettingsTabs page={current && route.page} open={open} />}
        <ProfileMenu ref={profile} openSettings={() => openAccount("general")} leaving={leaving} leave={leave} />
      </aside>
      <main aria-label={settings ? "Project Settings" : "Workspace"}>
        <div className="workspace-center">
          <header className="workspace-header flex">
            <Button
              ref={toggle}
              kind="ghost"
              size="icon"
              aria-label={sidebarOpen ? "Close sidebar" : "Open sidebar"}
              aria-controls="sidebar"
              aria-describedby="sidebar-news"
              aria-expanded={sidebarOpen}
              onClick={() => (mobile ? setDrawerOpen(!drawerOpen) : setDesktopOpen(!desktopOpen))}
            >
              <PanelLeft aria-hidden="true" />
              {!sidebarOpen && !settings && current && <News id="sidebar-news" project={current} route={route} />}
            </Button>
            {!settings && current && <Title project={current} route={route} />}
          </header>
          {route.at === "crew" && current && <Crew key={current.id} project={current} inert={blocked} open={open} />}
          {!settings && route.at !== "crew" && current && (
            <Chat key={current.id + path} project={current} route={route} inert={blocked} openAccounts={() => openAccount("accounts")} />
          )}
          {!settings && projects?.length === 0 && (
            <div className="no-project">
              <h1>Create a project to start</h1>
              <p>Each project has a Manager. Tell it what you want, and it does the work or hires members for it.</p>
              <Button kind="primary" onClick={() => open({ at: "new-project" })}>
                Create project
              </Button>
            </div>
          )}
        </div>
        {current && (
          <Panes
            project={current.id}
            member={route.at === "manager" ? current.manager : route.at === "member" && !lost ? route.member : undefined}
            blocked={blocked}
          />
        )}
        {settings && current && (
          <div key={current.id + route.page} className="settings-scroll" inert={drawerOpen}>
            <ChunkBoundary
              resetKey={current.id + route.page}
              title="Couldn’t open Project settings"
              backLabel="Back to chat"
              onBack={() => open({ at: "manager" })}
            >
              <Suspense fallback={null}>
                <ProjectSettings project={current} page={route.page} last={projects?.length === 1} />
              </Suspense>
            </ChunkBoundary>
          </div>
        )}
        {drawerOpen && <div aria-hidden="true" className="sidebar-shade" onClick={dismissDrawer} />}
      </main>
      {accountLoaded && (
        <ChunkBoundary
          modal
          resetKey={String(accountOpen)}
          title="Couldn’t open Account settings"
          backLabel="Close"
          onBack={() => {
            setAccountOpen(false);
            setAccountLoaded(false);
            (profile.current ?? toggle.current)?.focus({ preventScroll: true });
          }}
        >
          <Suspense fallback={null}>
            <AccountSettings
              open={accountOpen}
              first={accountPage}
              onOpenChange={setAccountOpen}
              onCloseFocus={() => (profile.current ?? toggle.current)?.focus({ preventScroll: true })}
              signingOut={leaving}
              signOut={leave}
            />
          </Suspense>
        </ChunkBoundary>
      )}
    </div>
  );
}
