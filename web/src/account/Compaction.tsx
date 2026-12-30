import { useEffect, useState } from "react";
import type { Account } from "../api/generated.ts";
import { SettingRow, useToast } from "../ui/index.ts";
import { readTokens } from "./tokens.ts";

/** When the provider shortens a long conversation. Antigravity has no such setting. */
export function Compaction({ account, save }: { account: Account; save: (tokens: number) => void }) {
  const notify = useToast();
  const claude = account.provider === "claude";
  const value = account.compaction ? String(account.compaction) : "";
  const [draft, setDraft] = useState(value);
  useEffect(() => setDraft(value), [value]);
  const id = "compaction-" + account.id;

  function finish() {
    const tokens = readTokens(draft, account.provider);
    if (tokens === undefined)
      return notify(
        claude ? "Enter at least 100,000 tokens or clear the field." : "Enter a token count or clear the field.",
        true,
      );
    setDraft(tokens ? String(tokens) : "");
    if (tokens !== account.compaction) save(tokens);
  }

  return (
    <SettingRow name={claude ? "Auto-compaction window" : "Auto-compaction threshold"} htmlFor={id}>
      <div className="settings-field ade-input flex token-setting">
        <input
          id={id}
          className="grow"
          inputMode="numeric"
          placeholder="Provider default"
          title="Enter a token count or clear to use the provider default"
          value={draft}
          data-dirty={draft !== value || undefined}
          onChange={(e) => setDraft(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter") e.currentTarget.blur();
            if (e.key === "Escape") setDraft(value);
          }}
          onBlur={finish}
        />
        <span className="muted">tokens</span>
      </div>
    </SettingRow>
  );
}
