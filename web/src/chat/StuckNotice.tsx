import { useState } from "react";
import { call, explain } from "../api/client.ts";
import type { Member, StuckTurn } from "../api/generated.ts";
import { useToast } from "../ui/index.ts";
import { Ask } from "./Ask.tsx";

type Props = {
  project: string;
  member: string;
  stuck: StuckTurn;
  onChange: (member: Member) => void;
  /** Lets Core look at the turn once more, for example when the account works again. */
  again?: () => void;
  disabled: boolean;
};

/** Core can’t find out how a turn ended, so its agent waits. A person can continue without that turn. */
export function StuckNotice({ project, member, stuck: { turn, subagent }, onChange, again, disabled }: Props) {
  const notify = useToast();
  const [open, show] = useState(false);
  const [busy, setBusy] = useState(false);
  const last = subagent ? `the last turn of ${subagent}` : "the last turn";

  async function abandon() {
    setBusy(true);
    try {
      // It names the turn, so repeating it is harmless.
      onChange(await call("POST /v1/projects/{project}/members/{member}/abandon", { params: { project, member }, body: { turn } }));
      show(false);
      notify(`Continuing without ${last}. Its messages are sent again.`);
    } catch (error) {
      notify(explain(error, { busy: "The turn may still be running. Try again in a moment." }), true);
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="chat-problem flex">
      <span role="status">It’s unclear how {last} ended.</span>
      {again && (
        <button type="button" disabled={disabled} onClick={again}>
          Check again
        </button>
      )}
      <Ask
        label="Continue without it"
        title={`Continue without ${last}?`}
        confirm="Continue"
        busy={busy}
        open={open}
        show={show}
        onConfirm={() => void abandon()}
      >
        The turn may have finished after all. Its answer would then be lost. Work it already did stays. The messages it was working on are
        waiting and will be sent again.
      </Ask>
    </div>
  );
}
