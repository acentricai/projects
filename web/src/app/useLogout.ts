import { useState } from "react";
import { CallError } from "../api/client.ts";
import { logout } from "../api/session.ts";
import { useToast } from "../ui/index.ts";

/** Ends the session of this browser only, from the profile menu or the account settings. */
export function useLogout(onExit: () => void) {
  const notify = useToast();
  const [leaving, setLeaving] = useState(false);

  async function leave() {
    setLeaving(true);
    try {
      await logout();
      onExit();
    } catch (error) {
      if (error instanceof CallError && error.code === "signed_out") return;
      setLeaving(false);
      notify("Couldn’t log out. Try again.", true);
    }
  }

  return { leaving, leave };
}
