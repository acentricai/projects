// Executed with the pinned npm project as the module resolution root.
// The input stream stays open until initialization finishes and never yields a prompt.
import { query } from "@anthropic-ai/claude-agent-sdk";

const controller = new AbortController();
const stop = () => controller.abort();
process.once("SIGTERM", stop);
process.once("SIGINT", stop);
async function* input() {
  if (!controller.signal.aborted) {
    await new Promise(resolve => controller.signal.addEventListener("abort", resolve, {once: true}));
  }
}

const limits = process.argv[3] === "limits";
const env = { ...process.env };
if (limits) {
  // The blanket traffic switch also blocks refreshing Claude's usage cache.
  // Allow that lookup only in this prompt-free probe, with reporting off.
  delete env.CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC;
  env.DISABLE_TELEMETRY = "1";
  env.DISABLE_ERROR_REPORTING = "1";
  env.DISABLE_FEEDBACK_COMMAND = "1";
  env.DISABLE_INSTALLATION_CHECKS = "1";
}

const q = query({
  prompt: input(),
  options: {
    pathToClaudeCodeExecutable: process.argv[2],
    cwd: process.cwd(),
    env,
    abortController: controller,
    persistSession: false,
    settingSources: [],
    strictMcpConfig: true,
    tools: [], permissionMode: "dontAsk", permissionPrompts: "none",
    settingsDelivery: "initialize",
    settings: { fastMode: false, disableAllHooks: true, disableBundledSkills: true, autoMemoryEnabled: false },
  },
});
try {
  const { models } = await q.initializationResult();
  if (limits) {
    const read = q.usage_EXPERIMENTAL_MAY_CHANGE_DO_NOT_RELY_ON_THIS_API_YET;
    if (typeof read !== "function") {
      process.stdout.write(JSON.stringify({ rate_limits_available: false }));
    } else {
      const { subscription_type, rate_limits_available, rate_limits } =
        await read.call(q, { skipBehaviors: true });
      process.stdout.write(JSON.stringify({ subscription_type, rate_limits_available, rate_limits }));
    }
  } else {
    if (!Array.isArray(models)) throw new Error("Missing model list");
    process.stdout.write(JSON.stringify(models));
  }
} finally {
  stop();
  q.close();
}
