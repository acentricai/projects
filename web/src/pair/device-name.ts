const clients: [RegExp, string][] = [
  [/Electron\//, "Desktop"],
  [/Edg(A|iOS)?\//, "Edge"],
  [/OPR\//, "Opera"],
  [/(Firefox|FxiOS)\//, "Firefox"],
  [/(Chrome|CriOS)\//, "Chrome"],
  [/Safari\//, "Safari"],
];
// Phones also mention the system theirs is based on, so they come first.
const systems: [RegExp, string][] = [
  [/iPhone/, "iPhone"],
  [/iPad/, "iPad"],
  [/Android/, "Android"],
  [/Mac OS X/, "Mac"],
  [/Windows/, "Windows"],
  [/Linux|CrOS/, "Linux"],
];

/** Suggests a name for this device, such as "Mac Chrome" or "Mac Desktop". */
export function suggestName(userAgent: string) {
  const find = (list: [RegExp, string][]) =>
    list.find(([pattern]) => pattern.test(userAgent))?.[1];
  return [find(systems), find(clients) ?? "Browser"].filter(Boolean).join(" ");
}
