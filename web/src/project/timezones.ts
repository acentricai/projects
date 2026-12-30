/** The usual short names, for the names that browsers give to timezones. Those
 * that change in summer have further names to find them by. */
const shortNames: Record<string, [string, string?]> = {
  "Afghanistan Time": ["AFT"],
  "Alaska Time": ["AKT", "AKST AKDT"],
  "Arabian Standard Time": ["AST"],
  "Argentina Standard Time": ["ART"],
  "Armenia Standard Time": ["AMT"],
  "Atlantic Standard Time": ["AST"],
  "Atlantic Time": ["AT", "AST ADT"],
  "Australian Central Standard Time": ["ACST"],
  "Australian Central Time": ["ACT", "ACST ACDT"],
  "Australian Eastern Standard Time": ["AEST"],
  "Australian Eastern Time": ["AET", "AEST AEDT"],
  "Australian Western Standard Time": ["AWST"],
  "Azerbaijan Standard Time": ["AZT"],
  "Bangladesh Standard Time": ["BST"],
  "Bhutan Time": ["BTT"],
  "Brasilia Standard Time": ["BRT"],
  "British Time": ["GMT/BST"],
  "United Kingdom Time": ["GMT/BST", "British Time"],
  "Central Africa Time": ["CAT"],
  "Central European Standard Time": ["CET"],
  "Central European Time": ["CET", "CEST"],
  "Central Indonesia Time": ["WITA"],
  "Central Standard Time": ["CST"],
  "Central Time": ["CT", "CST CDT"],
  "Chile Time": ["CLT", "CLST"],
  "China Standard Time": ["CST"],
  "Colombia Standard Time": ["COT"],
  "Coordinated Universal Time": ["UTC"],
  "East Africa Time": ["EAT"],
  "Eastern European Standard Time": ["EET"],
  "Eastern European Time": ["EET", "EEST"],
  "Eastern Indonesia Time": ["WIT"],
  "Eastern Standard Time": ["EST"],
  "Eastern Time": ["ET", "EST EDT"],
  "Georgia Standard Time": ["GET"],
  "Greenwich Mean Time": ["GMT"],
  "Gulf Standard Time": ["GST"],
  "Hawaii Time": ["HST"],
  "Hong Kong Standard Time": ["HKT"],
  "India Standard Time": ["IST"],
  "Indochina Time": ["ICT"],
  "Iran Standard Time": ["IRST"],
  "Irish Time": ["GMT/IST"],
  "Israel Time": ["IST", "IDT"],
  "Japan Standard Time": ["JST"],
  "Korean Standard Time": ["KST"],
  "Malaysia Time": ["MYT"],
  "Maldives Time": ["MVT"],
  "Mauritius Standard Time": ["MUT"],
  "Moscow Standard Time": ["MSK"],
  "Mountain Standard Time": ["MST"],
  "Mountain Time": ["MT", "MST MDT"],
  "Myanmar Time": ["MMT"],
  "Nepal Time": ["NPT"],
  "New Zealand Time": ["NZT", "NZST NZDT"],
  "Newfoundland Time": ["NT", "NST NDT"],
  "Pacific Time": ["PT", "PST PDT"],
  "Pakistan Standard Time": ["PKT"],
  "Peru Standard Time": ["PET"],
  "Philippine Standard Time": ["PHT"],
  "Singapore Standard Time": ["SGT"],
  "South Africa Standard Time": ["SAST"],
  "Taiwan Standard Time": ["CST"],
  "Türkiye Standard Time": ["TRT"],
  "Uruguay Standard Time": ["UYT"],
  "Uzbekistan Standard Time": ["UZT"],
  "Venezuela Time": ["VET"],
  "West Africa Time": ["WAT"],
  "Western European Time": ["WET", "WEST"],
  "Western Indonesia Time": ["WIB"],
};

/** Browsers only know these cities by their old names. */
const newNames: Record<string, string> = {
  "Asia/Calcutta": "Kolkata",
  "Asia/Katmandu": "Kathmandu",
  "Asia/Rangoon": "Yangon",
  "Asia/Saigon": "Ho Chi Minh City",
  "Europe/Kiev": "Kyiv",
};

/** The places that stand for timezones with many of them. Otherwise it would be
 * the first in the alphabet, such as a station in Antarctica for Sydney. */
const wellKnown = [
  "Africa/Johannesburg",
  "Africa/Lagos",
  "Africa/Maputo",
  "Africa/Nairobi",
  "America/Anchorage",
  "America/Chicago",
  "America/Denver",
  "America/Halifax",
  "America/Los_Angeles",
  "America/Mexico_City",
  "America/New_York",
  "America/Panama",
  "America/Phoenix",
  "America/Puerto_Rico",
  "America/Santiago",
  "America/Sao_Paulo",
  "Asia/Bangkok",
  "Asia/Dubai",
  "Asia/Jakarta",
  "Asia/Kolkata",
  "Asia/Kuala_Lumpur",
  "Asia/Riyadh",
  "Asia/Seoul",
  "Asia/Shanghai",
  "Asia/Tashkent",
  "Asia/Vladivostok",
  "Australia/Adelaide",
  "Australia/Brisbane",
  "Australia/Perth",
  "Australia/Sydney",
  "Europe/Athens",
  "Europe/Berlin",
  "Europe/Lisbon",
  "Europe/London",
  "Europe/Moscow",
  "Pacific/Auckland",
];

export type Timezone = {
  /** The place that stands for it, such as Asia/Kolkata. Its rules are exact. */
  id: string;
  short: string;
  name: string;
  offset: string;
  keywords: string[];
};

/** Another browser may have chosen one that this one doesn't know. */
function isKnown(id: string) {
  try {
    return !!new Intl.DateTimeFormat("en-US", { timeZone: id });
  } catch {
    return false;
  }
}

function describe(id: string, style: "longGeneric" | "shortOffset") {
  const parts = new Intl.DateTimeFormat("en-US", {
    timeZone: id,
    timeZoneName: style,
  }).formatToParts();
  return parts.find((p) => p.type === "timeZoneName")?.value ?? id;
}

function minutes(offset: string) {
  const [, sign, hours, rest] = /([+-])(\d+):?(\d*)/.exec(offset) ?? [];
  return hours ? Number(sign + 1) * (Number(hours) * 60 + Number(rest)) : 0;
}

/** Short names come first, and of those with the same one the timezone of more
 * places: "ist" finds India before Israel, and "cet" Berlin before Algiers. */
export function matchTimezone(
  _id: string,
  search: string,
  [name, short, others, offset, ...places]: string[] = [],
) {
  const wanted = search.trim().toLowerCase();
  const has = (text: string) => text.toLowerCase().includes(wanted);
  if (short.toLowerCase() === wanted)
    return 0.9 + Math.min(places.length, 99) / 1000;
  if (has(short) || has(others)) return 0.8;
  return has(name) ? 0.6 : has(offset) || places.some(has) ? 0.4 : 0;
}

/** The timezone of a place, on its own. */
export function describeTimezone(id: string): Timezone {
  const place = [id.replaceAll("_", " "), newNames[id] ?? ""].join(" ");
  if (!isKnown(id))
    return { id, short: "", name: id, offset: "", keywords: [id, "", "", ""] };
  const name =
    id === "UTC" ? "Coordinated Universal Time" : describe(id, "longGeneric");
  const offset = describe(id, "shortOffset");
  const [short = offset, others = ""] = shortNames[name] ?? [];
  const keywords = [name, short, others, offset, place];
  return { id, short, name, offset, keywords };
}

/** Every timezone once, from west to east. Places with the same one are only
 * there to search for. The current place stands for its timezone. */
export function listTimezones(current: string): Timezone[] {
  const zones = new Map<string, Timezone>();
  const places = [
    current,
    "UTC",
    ...wellKnown,
    ...Intl.supportedValuesOf("timeZone"),
  ];
  for (const id of new Set(places)) {
    const zone = describeTimezone(id);
    const known = zones.get(zone.name);
    if (known) known.keywords.push(...zone.keywords.slice(4));
    else zones.set(zone.name, zone);
  }
  return [...zones.values()].sort(
    (a, b) =>
      minutes(a.offset) - minutes(b.offset) || a.name.localeCompare(b.name),
  );
}
