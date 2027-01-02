import { useEffect, useState } from "react";
import { useLive, useLiveStore } from "../api/useLive.ts";
import type { MemberMachine } from "../api/generated.ts";
import { memberList } from "../data/members.ts";

function unavailable(machine: MemberMachine, waking: boolean) {
  switch (machine.state) {
    case "starting": return machine.reason ? `Machine setup failed. ${machine.reason}` : "Setting up the Machine…";
    case "offline": return machine.idle || waking ? undefined : machine.reason || "The Machine is offline.";
    case "not_answering": return machine.reason || "The Machine isn’t answering.";
    case "restarting": return "Restarting the Machine…";
    case "updating": return "Updating the Machine…";
    case "update_needed": return "The Machine needs an update.";
  }
}

/** Reads only Core's view of the Machine. Mounting a tab below this gate
 * contacts the Machine, so an idle one waits for an explicit action. */
export function useMachine(project: string, member: string, visible: boolean, hasTab: boolean) {
  const live = useLiveStore();
  const { value: members, error } = useLive(memberList(project));
  const owner = members?.find(m => m.id === member);
  const machine = owner?.machine;
  // A restored tab might have been away for hours. Don't reconnect on a
  // cached “ready”: check with Core first, without contacting the Machine.
  const [cached] = useState(() => visible && hasTab ? machine : undefined);
  useEffect(() => {
    if (cached) live.refresh(memberList(project));
  }, [live, project, cached]);
  const [waking, allowWake] = useState(false);
  useEffect(() => {
    // An explicit wake can clear idle before the Machine is ready. Don't
    // cancel the request that is waking it during that transition.
    if (machine?.state !== "offline" || !visible) allowWake(false);
  }, [machine?.state, visible]);
  const waiting = !machine || machine === cached;
  const problem = waiting
    ? error ? "Couldn’t check the Machine." : "Checking the Machine…"
    : unavailable(machine, waking);
  return { problem, archived: owner?.archived, asleep: machine?.idle && !waking, wake: () => allowWake(true) };
}
