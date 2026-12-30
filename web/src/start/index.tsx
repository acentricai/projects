// The door of web-start: setup and "Create project". The app uses only what
// this file exports. Until that piece lands, it is a placeholder.
import type { ReactNode } from "react";
import { leaveNewProject } from "../app/route.ts";
import { Button, Welcome, WelcomeForm } from "../ui/index.ts";

/** Shows the steps of setup until it is done, and then the product. */
export function Setup({ children }: { children: ReactNode }) {
  return children;
}

/** The screen at /new. After creating, it calls rememberProject and opens the Manager. */
export function NewProject() {
  return (
    <Welcome title="Create project">
      <WelcomeForm>
        <Button kind="ghost" onClick={leaveNewProject}>
          Cancel
        </Button>
      </WelcomeForm>
    </Welcome>
  );
}
