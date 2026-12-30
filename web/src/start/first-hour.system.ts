import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { after, test } from "node:test";
import { button, heading, journeys, shot } from "../../journeys/browser.ts";
import { startReal, type Scene } from "../../journeys/real.ts";

const { page } = journeys();
const say = (id: string, content: string) => ({ calls: [{ id, name: "send_message", arguments: { to: "human", content } }] });
const bash = (id: string, command: string) => ({ calls: [{ id, name: "bash", arguments: { command, wait: 20 } }] });
const done = { finish: "Done" };

const scenes: Scene[] = [
  { when: "previous attempt", steps: [say("back", "Back after the restart."), done] },
  { when: "Take your time", steps: [say("begin", "Working on it."), { wait: true }] },
  { when: "Introduce yourself", steps: [say("hello", "Hello from the researcher."), done] },
  {
    when: "Send my file back",
    steps: [bash("file", `tools message send human --attach "$(find ~/.agent/attachments -name numbers.csv)" "Here it is."`), done],
  },
  {
    when: "Hire a researcher",
    steps: [
      bash(
        "hire",
        `account=$(tools account current | grep -o 'a-[a-z0-9]*' | head -1)
tools member create --name Researcher --account "$account" --model scripted --message "Introduce yourself" --idempotency-key once`,
      ),
      done,
    ],
  },
];

let real: Awaited<ReturnType<typeof startReal>> | undefined;
after(() => real?.stop());

test("a new user gets from the pairing link to working agents", { skip: process.platform !== "linux" }, async () => {
  real = await startReal(scenes);
  const p = await page();
  await p.goto(await real.pairingLink());
  await button(p, "Connect").click();

  await heading(p, "Connect your accounts");
  await button(p, "Connect Claude").click();
  await p.getByPlaceholder("Paste the code").fill("wrong");
  await button(p, "Connect").click();
  await p.getByText("That code didn’t work.").first().waitFor();
  await p.getByPlaceholder("Paste the code").fill("test-code");
  await button(p, "Connect").click();
  await button(p, "Add another Claude account").waitFor();
  await button(p, "Continue").click();
  await p.getByLabel("Boat API key").fill("boat_test");
  await button(p, "Connect").click();
  await p.getByText("test-user").waitFor(); // GitHub asks by itself.
  await button(p, "Continue").click();
  await p.getByLabel("Your name").fill("Test User");
  await button(p, "Let’s Build").click();

  await heading(p, "Name your project");
  await p.getByLabel("Project name", { exact: true }).fill("Atlas");
  await button(p, "Gradient 3").click();
  await button(p, "Continue").click();
  await button(p, "Continue").click();
  await button(p, "Connect a computer").click();
  await button(p, "Connect machine").click();
  await button(p, "Copy command").click();
  await p.getByText("Command copied").first().waitFor();
  await real.install(await p.evaluate(() => navigator.clipboard.readText()));
  await p.getByRole("dialog").waitFor({ state: "detached" });
  await button(p, "Create project").click();
  await button(p, "Project, Atlas").locator(".a2").waitFor();

  const prompt = p.getByRole("form", { name: "Prompt composer" }).getByRole("textbox");
  async function send(text: string) {
    await prompt.fill(text);
    await prompt.press("Enter");
  }
  await p.locator("input[type=file]").first().setInputFiles({ name: "numbers.csv", mimeType: "text/csv", buffer: Buffer.from("1,2,3\n") });
  await send("Send my file back");
  await p.getByText("Here it is.").waitFor();
  const download = p.waitForEvent("download");
  await p.getByText("numbers.csv").last().click();
  assert.equal(await readFile(await (await download).path(), "utf8"), "1,2,3\n");

  await p.keyboard.press("Control+j");
  const terminal = p.locator(".xterm-rows");
  await terminal.filter({ hasText: "$" }).waitFor(); // Before, it ignores what is typed.
  await p.locator(".xterm-helper-textarea").focus();
  await p.keyboard.type("echo $((40 + 2)) from the terminal\n");
  await terminal.getByText("42 from the terminal").waitFor();
  await shot(p, "first-hour");

  await send("Take your time");
  await p.getByText("Working on it.").waitFor();
  await real.crash();
  await p.getByText("Back after the restart.").waitFor({ timeout: 30_000 });
  await p.reload();
  await p.getByText("Back after the restart.").waitFor();

  await send("Hire a researcher");
  await button(p, "Researcher").click();
  await p.getByText("Hello from the researcher.").waitFor();
});
