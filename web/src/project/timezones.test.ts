import assert from "node:assert/strict";
import { test } from "node:test";
import {
  describeTimezone,
  listTimezones,
  matchTimezone,
} from "./timezones.ts";

const find = (current: string, search: string) =>
  listTimezones(current)
    .map((zone) => ({
      zone,
      score: matchTimezone(zone.id, search, zone.keywords),
    }))
    .filter(({ score }) => score > 0)
    .sort((a, b) => b.score - a.score)
    .map(({ zone }) => zone);

test("lists every timezone once, with the current place for its own", () => {
  for (const current of [
    "Asia/Calcutta",
    "Asia/Kolkata",
    "Europe/Vienna",
    "UTC",
  ]) {
    const zones = listTimezones(current);
    assert.equal(new Set(zones.map(({ name }) => name)).size, zones.length);
    assert.equal(zones.filter(({ id }) => id === current).length, 1, current);
    assert.ok(zones.length > 100);
  }
});

test("finds timezones by short name, name, place and offset", () => {
  for (const [search, name] of [
    ["ist", "India Standard Time"],
    [" IST ", "India Standard Time"],
    ["kolkata", "India Standard Time"],
    ["cet", "Central European Time"],
    ["pst", "Pacific Time"],
    ["edt", "Eastern Time"],
    ["berlin", "Central European Time"],
    ["new york", "Eastern Time"],
    ["utc", "Coordinated Universal Time"],
    ["japan", "Japan Standard Time"],
    ["+5:45", "Nepal Time"],
  ]) {
    assert.equal(find("Asia/Calcutta", search)[0]?.name, name, search);
  }
  assert.deepEqual(find("UTC", "nowhere"), []);
});

test("a well-known place stands for each timezone", () => {
  for (const [search, id] of [
    ["berlin", "Europe/Berlin"],
    ["paris", "Europe/Berlin"],
    ["bst", "Asia/Dhaka"],
    ["british", "Europe/London"],
    ["sydney", "Australia/Sydney"],
    ["kst", "Asia/Seoul"],
    ["eet", "Europe/Athens"],
    ["new zealand", "Pacific/Auckland"],
  ]) {
    assert.equal(find("UTC", search)[0]?.id, id, search);
  }
  // But the current one stays as it is.
  assert.equal(find("Africa/Cairo", "eet")[0]?.id, "Africa/Cairo");
});

test("shows a timezone that this browser doesn't know", () => {
  assert.equal(describeTimezone("Mars/Base").name, "Mars/Base");
  assert.equal(find("Mars/Base", "mars")[0]?.id, "Mars/Base");
  assert.equal(find("Mars/Base", "berlin")[0]?.id, "Europe/Berlin");
});
