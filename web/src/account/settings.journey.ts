import assert from "node:assert/strict";
import { test } from "node:test";
import type { Page } from "playwright-core";
import { withAccounts } from "../../journeys/accounts.ts";
import { button, journeys, phone, shot } from "../../journeys/browser.ts";
import { Failure, fakeProject } from "../../journeys/fake.ts";

const { fake: start, paired } = journeys();

async function begin() {
  const core = withAccounts(await start());
  core.fake.projects = [fakeProject("pr-one", "Default")];
  const p = await paired(core.fake);
  return { core, fake: core.fake, p, dialog: await openSettings(p) };
}
async function openSettings(p: Page) {
  await p.getByRole("button", { name: /^Profile, / }).click();
  await p.getByRole("menuitem", { name: "Settings", exact: true }).click();
  const dialog = p.getByRole("dialog", { name: "Account settings" });
  await dialog.waitFor();
  return dialog;
}
type Place = Awaited<ReturnType<typeof openSettings>>;
const press = (place: Place, name: string) => place.getByRole("button", { name, exact: true }).click();
const notice = (p: Page, text: string | RegExp) => p.locator(".ade-toast[data-state=open]").getByText(text).waitFor();
const focused = (place: Place) => place.evaluate((el) => el === document.activeElement);
const copied = (p: Page) => p.evaluate(() => navigator.clipboard.readText());

test("searches, edits the profile and gives the focus back", async () => {
  const { fake, p, dialog } = await begin();
  const name = dialog.getByLabel("Display name");
  const search = dialog.getByLabel("Search settings");
  await shot(p, "account-general");
  await p.keyboard.press("/");
  assert.ok(await focused(search));
  await search.fill("nothing like this");
  await dialog.getByText("No settings found").waitFor();
  await search.press("Escape");
  assert.equal(await search.inputValue(), "");
  await search.fill("name");
  await search.press("Enter");
  assert.ok(await focused(name));

  await name.fill("Discard this");
  await name.press("Escape");
  assert.equal(await name.inputValue(), "Test User"); // And the window is still open.
  await name.fill("   ");
  await name.press("Enter");
  await notice(p, "Enter a display name.");
  assert.equal(await name.inputValue(), "Test User");
  // Two edits at once: the second one waits for the revision of the first.
  await name.fill("  New name  ");
  await press(dialog, "Gradient 4");
  await notice(p, "Profile avatar updated");
  await p.locator(".profile-bar", { hasText: "New name" }).locator(".a3").waitFor();
  assert.equal(fake.owner.revision, 3);

  // An edit from elsewhere that this browser has not heard of.
  fake.silent = true;
  fake.owner = { ...fake.owner, name: "Elsewhere", revision: 9 };
  await name.fill("Mine");
  await name.press("Enter");
  await notice(p, /changed elsewhere/);
  assert.equal(fake.owner.name, "Elsewhere");
  await name.fill("Mine");
  await name.press("Enter");
  await notice(p, "Display name updated");
  assert.equal(fake.owner.name, "Mine");
  fake.silent = false;

  // An edit from elsewhere that arrives while someone types is shown, not replaced.
  const elsewhere = (change: Partial<typeof fake.owner>) => {
    fake.owner = { ...fake.owner, ...change, revision: fake.owner.revision + 1 };
    fake.changed("owner", "owner");
  };
  await name.fill("Typing");
  elsewhere({ name: "Other tab" });
  await p.locator(".profile-bar", { hasText: "Other tab" }).waitFor();
  assert.equal(await name.inputValue(), "Typing");
  await name.press("Enter");
  await notice(p, /changed elsewhere/);
  assert.equal(await name.inputValue(), "Other tab");
  assert.equal(fake.owner.name, "Other tab");
  // Another setting does not stand in the way.
  await name.fill("Typing");
  elsewhere({ avatar: { gradient: 5 } });
  await p.locator(".profile-bar .a5").waitFor();
  await name.press("Enter");
  await notice(p, "Display name updated");
  assert.equal(fake.owner.name, "Typing");
  assert.equal(fake.owner.avatar.gradient, 5);

  // A 2 × 1 PNG, resized by the picker to a 256 × 256 avatar.
  const buffer = Buffer.from("iVBORw0KGgoAAAANSUhEUgAAAAIAAAABCAIAAAB7QOjdAAAADUlEQVR4nGP4zwAE/wEHAAH/4iOeWQAAAABJRU5ErkJggg==", "base64");
  await dialog.getByLabel("Profile image").setInputFiles({ name: "a.png", mimeType: "image/png", buffer });
  await notice(p, "Profile avatar updated");
  const size = await dialog.locator("img.avatar").evaluate((img: HTMLImageElement) => img.decode().then(() => img.naturalWidth));
  assert.equal(size, 256);
  const chooser = p.waitForEvent("filechooser");
  await press(dialog, "Upload image");
  elsewhere({ avatar: { gradient: 2 } });
  await p.locator(".profile-bar .a2").waitFor();
  await (await chooser).setFiles({ name: "a.png", mimeType: "image/png", buffer });
  await notice(p, /changed elsewhere/);
  assert.equal(fake.owner.avatar.gradient, 2);
  await dialog.getByLabel("Profile image").setInputFiles({ name: "a.png", mimeType: "image/png", buffer: Buffer.from("no") });
  await notice(p, "Can’t read that image. Try another.");

  // Closing saves what is still being typed.
  await name.fill("Test User");
  await press(dialog, "Close settings");
  await dialog.waitFor({ state: "detached" });
  await button(p, "Profile, Test User").waitFor();
  await openSettings(p);
  await p.keyboard.press("Escape");
  if (await dialog.isVisible()) await p.keyboard.press("Escape"); // The first one can close a message.
  await dialog.waitFor({ state: "detached" });
  assert.ok(await focused(button(p, "Profile, Test User")));
});

test("changes the theme here and in other tabs", async () => {
  const { fake, p, dialog } = await begin();
  const other = await p.context().newPage();
  await other.goto(fake.origin);
  const theme = (page: Page, value: string) => page.locator(`html[data-theme="${value}"]`).waitFor({ state: "attached" });
  assert.ok(await dialog.getByRole("radio", { name: "Dark" }).isChecked());
  await dialog.getByText("Light", { exact: true }).click();
  await theme(p, "light");
  await theme(other, "light");
  await shot(p, "account-light");
  await p.emulateMedia({ colorScheme: "dark" });
  await dialog.getByText("System", { exact: true }).click();
  await theme(p, "dark");
  await p.emulateMedia({ colorScheme: "light" });
  await theme(p, "light");
  await dialog.getByRole("radio", { name: "System" }).press("ArrowLeft");
  await theme(p, "dark");
});

test("shows a message that arrives just as the time of the last one is up", async () => {
  const { p, dialog } = await begin();
  await press(dialog, "Pair device");
  await dialog.getByText("Use once on a trusted device").waitFor();
  // The time of the first message is up after the second one is set, and before React draws it.
  await p.evaluate(() => {
    let timeUp: () => void;
    const { setTimeout } = window;
    window.setTimeout = ((run: () => void, ms?: number) => {
      if (ms !== 3400) return setTimeout(run, ms);
      timeUp = run; // Only this test ends the time, however slow the computer is.
      return 0;
    }) as typeof setTimeout;
    const write = navigator.clipboard.writeText.bind(navigator.clipboard);
    navigator.clipboard.writeText = async (text) => {
      const first = timeUp; // The second message can already be on screen, with a time of its own.
      await write(text);
      if (!text.includes("/pair#")) return;
      const { postMessage } = MessagePort.prototype; // React draws when it gets one.
      const held: (() => void)[] = [];
      MessagePort.prototype.postMessage = function (...message: unknown[]) {
        held.push(() => Reflect.apply(postMessage, this, message));
      };
      setTimeout(() => {
        first();
        MessagePort.prototype.postMessage = postMessage;
        for (const send of held) send();
      });
    };
  });
  await press(dialog, "Copy pairing key");
  await notice(p, "Pairing key copied");
  await press(dialog, "Copy pairing link");
  await notice(p, "Pairing link copied");
});

test("pairs one more device and disconnects it", async () => {
  const { fake, p, dialog } = await begin();
  await dialog.getByText("This device", { exact: true }).waitFor();
  await press(dialog, "Pair device");
  await dialog.getByText("Use once on a trusted device").waitFor();
  assert.equal(await dialog.locator("code").textContent(), "••••••••••••••••");
  await press(dialog, "Copy pairing key");
  await notice(p, "Pairing key copied");
  const key = await copied(p);
  await press(dialog, "Show key");
  assert.equal(await dialog.locator("code").textContent(), key);
  await shot(p, "account-pairing");
  await press(dialog, "Copy pairing link");
  await notice(p, "Pairing link copied");
  assert.equal(await copied(p), fake.origin + "/pair#" + key);

  // After a reload, only its existence is known.
  await p.reload();
  await openSettings(p);
  await dialog.getByText("A key is active.").waitFor();
  assert.equal(await dialog.locator("code").count(), 0);
  await press(dialog, "Replace key");
  await dialog.locator("code").waitFor();
  await press(dialog, "Cancel key");
  await notice(p, "Pairing key cancelled");
  await press(dialog, "Pair device");
  await dialog.locator("code").waitFor();
  fake.expireKeys();
  await dialog.locator("code").waitFor({ state: "detached" });

  const other = await paired(fake, { name: "Other" });
  await dialog.getByText("Other", { exact: true }).waitFor();
  const names = await dialog.locator(".device-row .setting-label span").allTextContents();
  assert.deepEqual(names, ["Office Mac", "Other"]);
  await press(dialog, "Disconnect");
  await dialog.getByText("Disconnect this device?").waitFor();
  await press(dialog, "Cancel");
  await press(dialog, "Disconnect");
  await press(dialog, "Disconnect");
  await notice(p, "Device disconnected");
  await other.waitForURL("**/pair");
  assert.deepEqual(fake.devices().map((d) => d.name), ["Office Mac"]);
});

test("manages the accounts at the providers", async () => {
  const { core, fake, p, dialog } = await begin();
  core.accounts.accounts[1]!.state = "unverified";
  await dialog.getByLabel("Search settings").fill("claude");
  await dialog.getByLabel("Search settings").press("Enter");
  const cards = dialog.locator(".account-card");
  const add = async (provider: string) => {
    await press(dialog, "Add account");
    await p.getByRole("menuitem", { name: provider, exact: true }).click();
  };
  await cards.nth(1).getByText("Pro", { exact: true }).waitFor(); // Unverified ones are checked by themselves.
  assert.equal(await cards.count(), 3);
  await shot(p, "account-providers");

  await add("Antigravity");
  await dialog.getByLabel("Code from Google").waitFor();
  await press(dialog, "Cancel");
  await dialog.getByRole("button", { name: "Add account" }).waitFor();
  assert.equal(await p.getByText("Account connected").count(), 0);
  await add("ChatGPT");
  await dialog.getByText("TEST-CODE").waitFor();
  await shot(p, "account-sign-in");
  core.signedIn();
  await notice(p, "Account connected");

  await add("Claude");
  await p.reload();
  await openSettings(p);
  await press(dialog, "Accounts");
  const code = dialog.getByLabel("Code from Anthropic");
  await code.fill("bad");
  await press(dialog, "Connect");
  await dialog.locator('input[aria-invalid="true"]').waitFor();
  await code.fill("approved");
  await press(dialog, "Connect");
  await notice(p, "Account connected");
  const last = cards.last();
  assert.equal(await cards.count(), 5);
  await last.locator(".account-header").click();
  const window = last.getByLabel("Auto-compaction window");
  await window.fill("99999");
  await window.press("Enter");
  await notice(p, /at least 100,000/);
  await window.focus();
  await window.press("Escape");
  // Leaving one field starts its save, and the next one follows at once.
  await last.getByLabel("Account name").fill("Work");
  await window.fill("140000");
  await window.press("Enter");
  await notice(p, "Automatic compaction updated");
  await last.getByText("Claude · Work").waitFor();
  assert.equal(core.accounts.accounts[4]!.compaction, 140_000);
  await shot(p, "account-provider-open");
  const account = core.accounts.accounts[4]!;
  await last.getByLabel("Account name").fill("Typing");
  Object.assign(account, { name: "Other tab", revision: account.revision + 1 });
  fake.changed("account", account.id);
  await last.getByText("Claude · Other tab").waitFor();
  await last.getByLabel("Account name").press("Enter");
  await notice(p, /changed elsewhere/);
  assert.equal(core.accounts.accounts[4]!.name, "Other tab");
  await window.fill("150000");
  Object.assign(core.accounts.accounts[4]!, { name: "Third tab", compaction: 200_000, revision: core.accounts.accounts[4]!.revision + 1 });
  fake.changed("account", account.id);
  await last.getByText("Claude · Third tab").waitFor();
  assert.equal(await window.inputValue(), "150000");
  await window.press("Enter");
  await notice(p, /changed elsewhere/);
  assert.equal(await window.inputValue(), "200000");
  assert.equal(core.accounts.accounts[4]!.compaction, 200_000);
  await window.fill("");
  await window.press("Enter");
  await notice(p, "Automatic compaction updated");
  assert.equal(core.accounts.accounts[4]!.compaction, 0);

  await press(last, "Sign out");
  await last.getByText("Sign out of Claude · Third tab?").waitFor();
  await press(last, "Sign out");
  await last.getByText("Signed out").waitFor();
  await press(last, "Reconnect");
  await code.fill("approved");
  await press(dialog, "Connect");
  await notice(p, "Account connected");
  assert.equal(await cards.count(), 5);
  await press(last, "Sign out");
  await press(last, "Sign out");
  const removal = "DELETE /v1/accounts/{account}";
  const works = fake.routes.get(removal)!;
  fake.routes.set(removal, () => {
    throw new Failure("busy");
  });
  await press(last, "Remove account");
  await last.getByText("Remove this profile?").waitFor();
  await press(last, "Remove account");
  await notice(p, /An agent is using this account/);
  fake.routes.set(removal, works);
  await press(last, "Remove account");
  await notice(p, "Account removed");
  assert.equal(await cards.count(), 4);

  // A provider that does not answer delays only its own row.
  core.silent.add("ac-codex");
  await press(dialog, "Refresh accounts");
  await cards.first().getByText("Unavailable").waitFor();
  await cards.nth(1).getByText("Pro", { exact: true }).waitFor();
  await cards.nth(2).locator(".account-header").click();
  assert.equal(await cards.nth(2).getByText(/Auto-compaction/).count(), 0); // Antigravity has none.
});

test("replaces the key for Boat", async () => {
  const { core, p, dialog } = await begin();
  await press(dialog, "Sandboxes");
  const field = dialog.getByLabel("Boat API key");
  await dialog.getByText("boat@example.test").waitFor();
  await dialog.getByText("Connected", { exact: true }).waitFor();
  await press(dialog, "Change key");
  await field.fill("boat_discard");
  await field.press("Escape");
  const change = dialog.getByRole("button", { name: "Change key" });
  await change.waitFor();
  assert.ok(await focused(change));
  await change.click();
  assert.equal(await field.inputValue(), "");
  await field.fill("boat_bad");
  await press(dialog, "Save key");
  await notice(p, /Boat didn’t accept/);
  await field.fill("boat_other");
  await field.press("Enter");
  await notice(p, /connected Boat account/);
  await field.fill("boat_replacement");
  await shot(p, "account-boat");
  await field.press("Enter");
  await notice(p, "Boat API key updated");

  await change.click();
  core.boat = { ...core.boat, revision: "elsewhere" };
  await field.fill("boat_replacement");
  await field.press("Enter");
  await notice(p, /The Boat connection changed/);
  await change.waitFor();

  // The connection changes while the form is open, and this tab notices on focus.
  const refresh = () => p.evaluate(() => dispatchEvent(new Event("focus")));
  await change.click();
  await field.fill("boat_replacement");
  await refresh();
  await p.waitForTimeout(300);
  assert.equal(await field.inputValue(), "boat_replacement"); // Nothing has changed yet.
  core.boat = { ...core.boat, revision: "elsewhere again" };
  await refresh();
  await field.waitFor({ state: "detached" });
  await notice(p, /The Boat connection changed/);
  assert.equal(core.boat.revision, "elsewhere again");
  await change.click();
  assert.equal(await field.inputValue(), "");
  core.boat = { ...core.boat, managed: true };
  await refresh();
  await field.waitFor({ state: "detached" });
  await notice(p, "The server manages this Boat key now.");
  await dialog.getByText("Managed by server").waitFor();
  assert.equal(await change.count(), 0);
});

test("connects and disconnects own computers", async () => {
  const { core, fake, p, dialog } = await begin();
  await press(dialog, "Machines");
  await dialog.getByText(/Connect a Mac or Linux computer/).waitFor();
  await press(dialog, "Connect machine");
  await press(dialog, "Copy command");
  await notice(p, "Command copied");
  assert.equal(await copied(p), core.links[0]!.command);
  await shot(p, "account-install");
  await press(dialog, "Cancel");
  await press(dialog, "Connect machine");
  await p.reload(); // This browser finds its command again.
  await openSettings(p);
  await press(dialog, "Machines");
  await press(dialog, "Show command");
  assert.equal(await dialog.locator("code").textContent(), core.links[0]!.command);

  const [link] = core.links;
  core.links = [];
  core.machines = [
    { id: link!.id, name: "Studio Mac", os: "darwin", arch: "arm64", online: true, available: true },
    { id: "server", name: "Build Server", os: "linux", arch: "amd64", online: false, available: false, project: "pr-one" },
  ];
  fake.changed("machine", link!.id);
  await notice(p, "Machine connected");
  await dialog.getByText("Used by Default").waitFor();
  await dialog.getByText("Offline", { exact: true }).waitFor();
  await shot(p, "account-machines");
  assert.equal(await dialog.getByRole("button", { name: "Disconnect" }).count(), 1);
  await press(dialog, "Disconnect");
  await dialog.getByText(/Disconnect from Core\?/).waitFor();
  await press(dialog, "Disconnect");
  await notice(p, "Machine disconnected");
  assert.deepEqual(core.machines.map((m) => m.id), ["server"]);
});

test("adds, reconnects and disconnects GitHub accounts", async () => {
  const { core, fake, p, dialog } = await begin();
  await press(dialog, "GitHub");
  await dialog.getByText("Used for new commands in all projects").waitFor();
  assert.equal(await dialog.getByRole("button", { name: /^Disconnect/ }).count(), 0);
  await press(dialog, "Reconnect example-owner");
  await dialog.getByText("Reconnect @example-owner").waitFor();
  core.github.login = { ...core.github.login!, status: "failed", problem: "wrong_github" };
  fake.changed("github", "settings");
  await dialog.getByText("Sign in with @example-owner").waitFor();
  await press(dialog, "Cancel");
  await press(dialog, "Add account");
  await dialog.getByText("HUB-CODE").waitFor();
  await press(dialog, "Accounts");
  await press(dialog, "GitHub");
  await dialog.getByText("HUB-CODE").waitFor();
  core.authorized("example-work");
  await notice(p, "GitHub account connected");
  await shot(p, "account-github");
  await press(dialog, "Disconnect example-owner");
  await dialog.getByText("New commands will use @example-work.").waitFor();
  await press(dialog, "Cancel");
  await press(dialog, "Disconnect example-work");
  await press(dialog, "Disconnect");
  await notice(p, "GitHub account disconnected");
  assert.deepEqual(core.github.accounts.map((a) => a.name), ["example-owner"]);
});

test("fits on a phone", async () => {
  const core = withAccounts(await start());
  core.fake.projects = [fakeProject("pr-one", "Default")];
  core.machines = [{ id: "mac", name: "Studio Mac", os: "darwin", arch: "arm64", online: true, available: true }];
  const p = await paired(core.fake, { viewport: phone });
  await button(p, "Open sidebar").click();
  const dialog = await openSettings(p);
  await dialog.getByText("This device", { exact: true }).waitFor();
  await shot(p, "account-phone-general");
  for (const page of ["Accounts", "Sandboxes", "Machines", "GitHub"]) {
    await press(dialog, page);
    await shot(p, "account-phone-" + page.toLowerCase());
    assert.ok(await dialog.locator(".account-scroll").evaluate((el) => el.scrollWidth <= el.clientWidth), page + " is too wide");
  }
});
