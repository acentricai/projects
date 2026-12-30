import { useEffect, useRef } from "react";
import { useToast } from "../ui/index.ts";

type Known = { id: string; connected: boolean }[];

/**
 * Says so when a sign-in has succeeded. Core drops it then, but also after Cancel,
 * so only an account that was not connected before counts.
 */
export function useLoginNews(login: { id: string; account?: string } | undefined, accounts: Known, name: string) {
  const notify = useToast();
  const started = useRef<{ login: string; connected: Set<string> }>(undefined);
  useEffect(() => {
    const connected = accounts.filter((a) => a.connected).map(({ id }) => id);
    if (login) {
      if (started.current?.login !== login.id) started.current = { login: login.id, connected: new Set(connected) };
      return;
    }
    const before = started.current?.connected;
    started.current = undefined;
    if (before && connected.some((id) => !before.has(id))) notify(name + " connected");
  }, [login, accounts]);
}
