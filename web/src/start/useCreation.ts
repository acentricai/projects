import { useEffect, useRef, useState } from "react";
import { call, CallError } from "../api/client.ts";
import type { CreateProject, Project } from "../api/generated.ts";
import { useLive, useLiveStore } from "../api/useLive.ts";
import { replaceRoute } from "../app/route.ts";
import { rememberProject } from "../app/selection.ts";
import { projectList } from "../data/projects.ts";
import { useToast } from "../ui/index.ts";
import { readPassed, setupFacts, writePassed } from "./steps.ts";

const firstKey = "first-project";

function mark(first: boolean) {
  const others = readPassed().filter((what) => what !== firstKey);
  writePassed(first ? [...others, firstKey] : others);
}

/**
 * Creates one project, however often it is tried.
 *
 * The key is chosen when the screen opens and never afterwards, because creating
 * can start a paid Machine. While the installation has no project, it is
 * "first-project" in every tab. When that project exists, whoever wanted to create
 * it is taken there: another tab was faster, or the reply was lost. A reload
 * remembers what this tab wanted.
 */
export function useCreation() {
  const live = useLiveStore();
  const notify = useToast();
  const { value: facts } = useLive(setupFacts);
  const [first, setFirst] = useState(() => readPassed().includes(firstKey) || (!!facts && !facts.first_project));
  const [freshKey] = useState(() => crypto.randomUUID());
  const [busy, setBusy] = useState(false);
  const opened = useRef(false);

  // A reload does not clean up, but leaving this screen does.
  useEffect(() => {
    mark(first);
    return () => mark(false);
  }, [first]);

  function open(project: Project, words?: string) {
    if (opened.current) return;
    opened.current = true;
    if (words) notify(words);
    if (first) live.edit(setupFacts, (old) => old && { ...old, first_project: project.id });
    live.edit(projectList, (all) => all && [...all.filter(({ id }) => id !== project.id), project]);
    rememberProject(project.id);
    replaceRoute({ at: "manager" }, { at: "new-project" });
  }

  /** Opens the first project, or goes on with a fresh key if it was deleted. */
  async function openFirst(id: string, signal?: AbortSignal) {
    // The list on screen can be older than the facts, so read it again.
    const project = (await call("GET /v1/projects", { signal })).find((p) => p.id === id);
    if (signal?.aborted) return;
    if (project) open(project, "Your first project was already created.");
    else setFirst(false);
  }

  const existing = first && !busy ? facts?.first_project : undefined;
  useEffect(() => {
    if (!existing) return;
    const stopped = new AbortController();
    let timer: number;
    const attempt = () =>
      openFirst(existing, stopped.signal).catch(() => {
        if (!stopped.signal.aborted) timer = window.setTimeout(attempt, 3000);
      });
    void attempt();
    return () => {
      stopped.abort();
      clearTimeout(timer);
    };
  }, [existing]);

  /** Fails with a CallError. After "conflict", an earlier try has already created the project. */
  async function create(body: CreateProject) {
    if (busy || existing) return;
    setBusy(true);
    try {
      open(await call("POST /v1/projects", { body, key: first ? firstKey : freshKey, timeout: 65_000 }));
    } catch (error) {
      // Whatever went wrong, the project can exist now.
      live.refresh(setupFacts);
      live.refresh(projectList);
      if (first && error instanceof CallError && error.code === "conflict") {
        const { first_project } = await call("GET /v1/setup", {});
        if (first_project) return await openFirst(first_project);
      }
      throw error;
    } finally {
      setBusy(false);
    }
  }

  return { create, busy, ready: !!facts && !existing };
}
