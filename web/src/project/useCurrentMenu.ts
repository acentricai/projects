import { useEffect, useState } from "react";
import { changedElsewhere, useToast } from "../ui/index.ts";

// A menu opened on one value must not commit a choice against a different
// one that arrived from another tab while the person was choosing.
export function useCurrentMenu(value: string | number) {
  const [seen, setSeen] = useState<string | number>();
  const notify = useToast();
  useEffect(() => {
    if (seen !== undefined && seen !== value) {
      setSeen(undefined);
      notify(changedElsewhere, true);
    }
  }, [seen, value, notify]);
  return { open: seen === value, onOpenChange: (open: boolean) => setSeen(open ? value : undefined) };
}
