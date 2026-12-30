import { useEffect, useState } from "react";
import { useToast } from "./toast.tsx";

/** Copies text. Returns whether it worked. */
export async function copyText(text: string) {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    // Embedded browsers can block the clipboard API but still allow this.
    const copy = (event: ClipboardEvent) => {
      event.preventDefault();
      event.clipboardData?.setData("text/plain", text);
    };
    document.addEventListener("copy", copy, { once: true });
    const ok = document.execCommand("copy");
    document.removeEventListener("copy", copy);
    return ok;
  }
}

/** Copies text, and is `copied` for a moment afterwards. */
export function useCopy(failure: string) {
  const notify = useToast();
  const [copied, setCopied] = useState(false);
  useEffect(() => {
    if (!copied) return;
    const timer = window.setTimeout(() => setCopied(false), 1500);
    return () => window.clearTimeout(timer);
  }, [copied]);
  const copy = (text: string) =>
    copyText(text).then((ok) => (ok ? setCopied(true) : notify(failure, true)));
  return { copied, copy };
}
