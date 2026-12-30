const localNames = ["localhost", "127.0.0.1", "0.0.0.0", "[::1]"];
const hostname = (url: URL) => url.hostname.replace(/\.$/, "");

// Also used for hyperlinks supplied by a shell, not just for keyboard input.
export function address(input: string, appOrigin = location.origin): string | undefined {
  const text = input.trim();
  if (/[\x00-\x1f\x7f\\]/.test(text)) return;
  const target = /^\d{1,5}([/?#]|$)/.test(text)
    ? "http://localhost:" + text
    : /^(localhost|127\.0\.0\.1|0\.0\.0\.0|\[::1\])(:|[/?#]|$)/i.test(text)
      ? "http://" + text
      : /^https?:\/\//i.test(text)
        ? text
        : "https://" + text;
  // Don't let the URL parser repair missing hosts or decode disguised authorities.
  const authority = target.slice(target.indexOf("://") + 3).split(/[/?#]/, 1)[0];
  if (!authority || /[@%\s]|:$/.test(authority) || !URL.canParse(target)) return;
  const url = new URL(target);
  const app = new URL(appOrigin);
  const host = hostname(url);
  const local = localNames.includes(host);
  if (url.port === "0") return;
  const sameHost = host === hostname(app) || (local && localNames.includes(hostname(app)));
  if (sameHost && url.protocol === app.protocol && url.port === app.port) return;
  if (local) {
    if (url.protocol !== "http:" || !localNames.includes(authority.replace(/:\d+$/, "").toLowerCase())) return;
    url.hostname = "localhost";
  } else {
    if (url.protocol !== "https:" || !host.includes(".")) return;
    if (host.endsWith(".localhost") || /^127(?:\.\d+){3}$/.test(host)) return;
    if (!host.split(".").every((part) => /^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$/.test(part))) return;
  }
  return url.href;
}

/** Only toolbar visits go in history. Pages inside the sandbox manage their own. */
export function visitAddress({ urls, at }: { urls: string[]; at: number }, next: string) {
  if (next === urls[at]) return { urls, at };
  const updated = [...urls.slice(0, at + 1), next].slice(-50);
  return { urls: updated, at: updated.length - 1 };
}
