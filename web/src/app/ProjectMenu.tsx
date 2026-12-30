import * as Menu from "@radix-ui/react-dropdown-menu";
import { Check, ChevronsUpDown, Plus, Settings } from "lucide-react";
import { useLiveStore } from "../api/useLive.ts";
import { projectList, type Project } from "../data/projects.ts";
import { Avatar } from "../ui/index.ts";
import type { Route } from "./route.ts";

type Props = {
  projects: Project[];
  current?: Project;
  choose: (id: string) => void;
  open: (route: Route) => void;
};

/** Switches projects and leads to the settings of the current one. */
export function ProjectMenu({ projects, current, choose, open }: Props) {
  const live = useLiveStore();
  if (!current)
    return (
      <div className="sidebar-bar">
        <button className="sidebar-trigger flex" type="button" onClick={() => open({ at: "new-project" })}>
          <Plus aria-hidden="true" />
          New project
        </button>
      </div>
    );
  return (
    <div className="sidebar-bar">
      <Menu.Root modal={false} onOpenChange={(shown) => shown && live.refresh(projectList)}>
        <Menu.Trigger className="sidebar-trigger flex" aria-label={"Project, " + current.name}>
          <Avatar {...current?.avatar} />
          <span className="sidebar-name grow">{current.name}</span>
          <ChevronsUpDown aria-hidden="true" />
        </Menu.Trigger>
        <Menu.Portal>
          <Menu.Content className="ade-popup sidebar-menu project-menu" align="start" sideOffset={4} collisionPadding={10}>
            <Menu.Label className="project-menu-heading">Switch project</Menu.Label>
            <Menu.RadioGroup aria-label="Switch project" value={current.id} onValueChange={choose}>
              {projects.map((project) => (
                <Menu.RadioItem key={project.id} value={project.id} className="sidebar-item">
                  <Avatar {...project.avatar} />
                  <span className="sidebar-name grow">{project.name}</span>
                  {current.id === project.id && <Check aria-hidden="true" />}
                </Menu.RadioItem>
              ))}
            </Menu.RadioGroup>
            <Menu.Separator className="ade-sep" />
            <Menu.Item className="sidebar-item" onSelect={() => open({ at: "settings", page: "general" })}>
              <Settings aria-hidden="true" />
              Project Settings
            </Menu.Item>
            <Menu.Item className="sidebar-item" onSelect={() => open({ at: "new-project" })}>
              <Plus aria-hidden="true" />
              New project
            </Menu.Item>
          </Menu.Content>
        </Menu.Portal>
      </Menu.Root>
    </div>
  );
}
