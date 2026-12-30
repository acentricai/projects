import { useEffect, useEffectEvent, useRef, useState } from "react";
import * as Menu from "@radix-ui/react-dropdown-menu";
import {
  Blocks,
  ChevronDown,
  Ellipsis,
  Globe,
  Pencil,
  Plus,
  RefreshCw,
  Trash2,
} from "lucide-react";
import { call, CallError, explain } from "../api/client.ts";
import type { ProjectSetup, Resource, ResourceSettings } from "../api/generated.ts";
import { useLive, useLiveStore } from "../api/useLive.ts";
import type { Query } from "../api/live.ts";
import { projectList } from "../data/projects.ts";
import { Button, useToast } from "../ui/index.ts";
import { ResourceDialog, type ResourceAction } from "./ResourceDialog.tsx";
import { SetupFailure } from "./SetupFailure.tsx";
import { useCurrentMenu } from "./useCurrentMenu.ts";
import "./resources.css";

export function Resources({ project, setup }: { project: string; setup?: ProjectSetup }) {
  const live = useLiveStore();
  const query: Query<ResourceSettings> = {
    key: `projects/${project}/resources`,
    load: (signal) => call("GET /v1/projects/{project}/resources", { params: { project }, signal }),
    changedBy: ({ kind }) => kind === "project",
  };
  const { value: data, error } = useLive(query);
  const [action, setAction] = useState<ResourceAction>();
  const add = useRef<HTMLButtonElement>(null);
  const notify = useToast();

  function reload() {
    live.refresh(projectList);
    live.refresh(query);
  }

  function report(e: unknown) {
    if (e instanceof CallError && (e.code === "conflict" || e.code === "not_found")) live.refresh(query);
    return explain(e);
  }

  function update(row: Resource, remove = false) {
    live.edit(query, (old) => {
      if (!old) return old;
      if (old.resources.some((r) => r.id === row.id && r.revision > row.revision)) return old;
      const resources = old.resources.filter((v) => v.id !== row.id);
      if (!remove) resources.push(row);
      resources.sort((a, b) => a.name.localeCompare(b.name));
      return { ...old, resources };
    });
  }

  return (
    <div className="settings-page">
      <div className="flex between">
        <h1>Resources</h1>
        {data?.ready && (
          <Button
            ref={add}
            onClick={() => setAction({ kind: "add", trigger: add.current })}
          >
            <Plus aria-hidden="true" /> Add resource
          </Button>
        )}
      </div>
      {setup?.problem && !data?.ready ? (
        <SetupFailure
          key={`${setup.problem}/${setup.attempt}`}
          project={project}
          setup={setup}
          refresh={() => live.refresh(query)}
        />
      ) : error && (
        <div role="alert" className="settings-card settings-row between">
          <span>{explain(error)}</span>
          <Button onClick={reload}>Retry</Button>
        </div>
      )}
      {!data && !error && !setup?.problem && (
        <div className="secondary" role="status">
          Loading resources…
        </div>
      )}
      {data && !data.ready && !setup?.problem && (
        <div className="settings-card settings-row between">
          <span>Resources will be available when project setup finishes.</span>
          <Button onClick={reload}>Refresh</Button>
        </div>
      )}
      {data?.ready && (
        <section
          className="settings-card resource-list"
          aria-label="Project resources"
        >
          {data.resources.length === 0 && (
            <div className="resource-empty">
              <Blocks aria-hidden="true" />
              <h2>No resources yet</h2>
              <p>
                Connect a server to make its tools available in this project.
              </p>
            </div>
          )}
          {data.resources.map((row) => (
            <ResourceRow
              key={row.id}
              project={project}
              row={row}
              openDialog={setAction}
              onUpdated={update}
              onError={report}
            />
          ))}
        </section>
      )}
      {action && (
        <ResourceDialog
          project={project}
          action={action}
          onClose={() => setAction(undefined)}
          onError={report}
          onDone={(row) => {
            update(row, action.kind === "remove");
            setAction(undefined);
            notify(
              action.kind === "add"
                ? "Resource added"
                : action.kind === "edit"
                  ? "Resource updated"
                  : "Resource removed",
            );
          }}
        />
      )}
    </div>
  );
}

type RowProps = {
  project: string;
  row: Resource;
  openDialog: (action: ResourceAction) => void;
  onUpdated: (row: Resource) => void;
  onError: (e: unknown) => string;
};

function ResourceRow({
  project,
  row,
  openDialog,
  onUpdated,
  onError,
}: RowProps) {
  const menu = useCurrentMenu(row.revision);
  const [expanded, setExpanded] = useState(false);
  const [refreshing, setRefreshing] = useState(false);
  const trigger = useRef<HTMLButtonElement>(null);
  const notify = useToast();
  async function refresh() {
    setRefreshing(true);
    try {
      onUpdated(await call("POST /v1/projects/{project}/resources/{resource}/refresh", {
        params: { project, resource: row.id }, body: { revision: row.revision }, timeout: 65_000,
      }));
      notify("Tools refreshed");
    } catch (e) {
      notify(onError(e), true);
    } finally {
      setRefreshing(false);
    }
  }

  return (
    <div className="resource">
      <div className="flex resource-line">
        <button
          type="button"
          className="resource-heading flex grow"
          aria-expanded={expanded}
          aria-label={row.name + " tools"}
          onClick={() => setExpanded(!expanded)}
        >
          <Globe aria-hidden="true" />
          <span className="resource-identity grow">
            <span>{row.name}</span>
            <span className="muted" title={row.url}>
              {row.url}
            </span>
          </span>
          <span className="resource-count">
            {row.tool_count} {row.tool_count === 1 ? "tool" : "tools"}
          </span>
          <ChevronDown aria-hidden="true" />
        </button>
        <Menu.Root modal={false} {...menu}>
          <Menu.Trigger asChild>
            <Button
              ref={trigger}
              kind="ghost"
              size="icon"
              aria-label={"Actions for " + row.name}
              busy={refreshing}
            >
              {!refreshing && <Ellipsis aria-hidden="true" />}
            </Button>
          </Menu.Trigger>
          <Menu.Portal>
            <Menu.Content
              className="ade-popup sidebar-menu resource-menu"
              align="end"
              sideOffset={4}
              collisionPadding={8}
            >
              <Menu.Item
                className="sidebar-item"
                onSelect={() =>
                  openDialog({ kind: "edit", row, trigger: trigger.current })
                }
              >
                <Pencil aria-hidden="true" />
                Edit
              </Menu.Item>
              <Menu.Item
                className="sidebar-item"
                onSelect={() => void refresh()}
              >
                <RefreshCw aria-hidden="true" />
                Refresh tools
              </Menu.Item>
              <Menu.Separator className="ade-sep" />
              <Menu.Item
                className="sidebar-item red"
                onSelect={() =>
                  openDialog({ kind: "remove", row, trigger: trigger.current })
                }
              >
                <Trash2 aria-hidden="true" />
                Remove
              </Menu.Item>
            </Menu.Content>
          </Menu.Portal>
        </Menu.Root>
      </div>
      {expanded && (
        <ToolList
          key={row.revision}
          project={project}
          row={row}
          onError={onError}
        />
      )}
    </div>
  );
}

function ToolList({
  project,
  row,
  onError,
}: Pick<RowProps, "project" | "row" | "onError">) {
  const { value: tools, error } = useLive({
    key: `projects/${project}/resources/${row.id}/${row.revision}`,
    load: (signal) => call("GET /v1/projects/{project}/resources/{resource}/tools", {
      params: { project, resource: row.id }, query: { revision: row.revision }, signal,
    }),
    // These are saved tools. Refreshing them changes the row revision.
    changedBy: () => false,
  });
  const failed = useEffectEvent(onError);
  useEffect(() => {
    if (error) failed(error);
  }, [error]);

  return (
    <div className="resource-tools">
      {row.description && <p>{row.description}</p>}
      {error ? (
        <p role="alert" className="red">
          {explain(error)}
        </p>
      ) : !tools ? (
        <p role="status">Loading tools…</p>
      ) : tools.length === 0 ? (
        <p>This resource has no tools.</p>
      ) : (
        tools.map((tool) => (
          <div className="resource-tool" key={tool.name}>
            <code>
              {tool.name}
              {tool.args && <span className="muted"> {tool.args}</span>}
            </code>
            <span className="secondary">{tool.summary}</span>
          </div>
        ))
      )}
    </div>
  );
}
