import { useEffect, useState } from "react";
import type { Member } from "../api/generated.ts";

function what({ phase, machine }: Member) {
  switch (phase) {
    case "starting":
      return "Starting";
    case "inference":
      return "Thinking";
    case "tools":
      return machine.state === "ready" ? "Using tools" : "Waiting for the Machine";
    case "compacting":
      return "Summarizing earlier work";
    case "settling":
      return "Finishing";
    case "recovering":
      return "Checking how the last turn ended";
    default:
      return "Working";
  }
}

/** What a member does now, and for how long if that takes more than a minute. */
export function Working({ member }: { member: Member }) {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    setNow(Date.now());
    const timer = setInterval(() => setNow(Date.now()), 15_000);
    return () => clearInterval(timer);
  }, [member.phase_since]);
  const minutes = member.phase_since ? Math.floor((now - Date.parse(member.phase_since)) / 60_000) : 0;
  return (
    <>
      <span className="chat-dots" aria-hidden="true">
        <i />
        <i />
        <i />
      </span>
      {what(member)}…{minutes > 0 && ` ${minutes} min`}
    </>
  );
}
