// One native SDK query per turn. Only application-approved MCP results cross
// back into the query. Keep transport errors and diagnostics out of the prompt.
import { createHash } from "node:crypto";
import { PassThrough } from "node:stream";
import { createInterface } from "node:readline";
import { isDeepStrictEqual } from "node:util";
import { forkSession, getSessionMessages, importSessionToStore, query } from "@anthropic-ai/claude-agent-sdk";
import { Server } from "@modelcontextprotocol/sdk/server/index.js";
import { CallToolRequestSchema, ListToolsRequestSchema } from "@modelcontextprotocol/sdk/types.js";

const send = event => process.stdout.write(JSON.stringify(event) + "\n");
const input = createInterface({ input: process.stdin, crlfDelay: Infinity });
const waiting = new Map();
// An MCP callback covers only part of a tool's lifetime. Keep priority
// "next" from the assistant's tool_use through the SDK's tool_result.
const activeTools = new Set();
let immediateID;
let compacting = false;
const canInterrupt = () => !compacting && !waiting.size && !activeTools.size;
const controller = new AbortController();
const dir = process.cwd();
const prompts = new PassThrough({ objectMode: true });
let authorize;
let started = false;
let finished = false;
input.on("close", () => {
  // The Go host puts us in a dedicated process group. Never let a
  // disconnected tool turn into a model-visible error and continuation.
  if (!finished) {
    try { process.kill(-process.pid, "SIGKILL"); }
    catch { controller.abort(); }
  }
});
input.on("line", line => {
  const req = JSON.parse(line);
  if (started) {
    if (req.Type === "authorized" && authorize) return authorize();
    if (req.Type === "steer") return prompts.write({ ...req, interrupt: canInterrupt() });
    if (req.Type === "finish") return prompts.end();
    const resolve = waiting.get(req.ID);
    if (!resolve) return controller.abort();
    waiting.delete(req.ID);
    const content = [];
    if (req.Text || !req.Images?.length) content.push({ type: "text", text: req.Text });
    for (const image of req.Images ?? []) {
      content.push({ type: "image", mimeType: image.MIMEType, data: image.Data });
    }
    resolve({ content, isError: req.IsError });
    return;
  }
  started = true;
  run(req).catch(() => ({ type: "failure" })).then(event => {
    finished = true;
    send(event);
    input.close();
    process.stdin.unref();
  });
});

const wireName = name => "mcp__app__" + name;
function applicationTools(tools) {
  const server = new Server({ name: "app", version: "1" }, { capabilities: { tools: {} } });
  server.setRequestHandler(ListToolsRequestSchema, () => ({
    tools: tools.map(t => ({
      name: t.Name, description: t.Description, inputSchema: t.InputSchema,
      _meta: { "anthropic/alwaysLoad": true },
    })),
  }));
  server.setRequestHandler(CallToolRequestSchema, ({ params }) => new Promise(resolve => {
    const id = params._meta?.["claudecode/toolUseId"];
    if (!id || waiting.has(id)) {
      controller.abort();
      return;
    }
    waiting.set(id, resolve);
    send({ type: "tool", id, name: params.name, arguments: params.arguments ?? {} });
  }));
  return { app: { type: "sdk", name: "app", instance: server } };
}

function usage(u) {
  if (!u) return null;
  return {
    InputTokens: u.input_tokens == null ? null :
      u.input_tokens + (u.cache_read_input_tokens ?? 0) + (u.cache_creation_input_tokens ?? 0),
    CachedInputTokens: u.cache_read_input_tokens,
    CacheWriteTokens: u.cache_creation_input_tokens,
    OutputTokens: u.output_tokens,
  };
}

// Model usage includes summary calls that the main loop's usage omits.
// Native forks start their own counters.
function sessionUsage(models) {
  const entries = Object.values(models ?? {});
  if (!entries.length) return null;
  const total = key => entries.every(m => m[key] != null)
    ? entries.reduce((n, m) => n + m[key], 0) : null;
  return usage({
    input_tokens: total("inputTokens"),
    cache_read_input_tokens: total("cacheReadInputTokens"),
    cache_creation_input_tokens: total("cacheCreationInputTokens"),
    output_tokens: total("outputTokens"),
  });
}

function userContent(text, images, parts) {
  if (parts) return parts.flatMap(part => part.Images?.length
    ? userContent(part.Text, part.Images) : [{ type: "text", text: part.Text }]);
  if (!images?.length) return text;
  return [{ type: "text", text }, ...images.map(im => ({
    type: "image", source: { type: "base64", media_type: im.MIMEType, data: im.Data },
  }))];
}

async function* prompt(text, images, uuid, ready, parts) {
  if (!(await ready)) return;
  yield { type: "user", uuid, session_id: "", parent_tool_use_id: null,
    message: { role: "user", content: userContent(text, images, parts) } };
  // The shared coordinator allows one unresolved submission at a time.
  for await (const req of prompts) {
    // A tool can start or finish between reading stdin and yielding.
    const priority = req.interrupt && canInterrupt() ? "now" : "next";
    if (priority === "now") immediateID = req.ID;
    yield { type: "user", uuid: req.ID, session_id: "", parent_tool_use_id: null,
      priority, message: { role: "user", content: userContent(req.Text, req.Images, req.Parts) } };
  }
}

// Match provider.DigestImages without returning image bytes over the
// inspection pipe. The adapter checks user and steer digests. Applications
// reconcile native tool outcomes against their own event log.
function inspectContent(parts, tool = false) {
  if (!Array.isArray(parts) || !parts.length) return null;
  const hasText = parts[0]?.type === "text";
  let text = hasText ? parts[0].text : "";
  if (typeof text !== "string") return null;
  if (hasText && parts.length === 1) return { text };
  let count = 0;
  const layout = hasText ? [{ TextBytes: Buffer.byteLength(text), ImageCount: 0 }] : [];
  const hash = createHash("sha256");
  for (let i = hasText ? 1 : 0; i < parts.length; i++) {
    const block = parts[i];
    if (!tool && block?.type === "text" && typeof block.text === "string" && block.text) {
      text += "\n\n" + block.text;
      layout.push({ TextBytes: Buffer.byteLength(block.text), ImageCount: 0 });
      continue;
    }
    const s = block?.source;
    if (block?.type !== "image" || s?.type !== "base64" ||
        !["image/png", "image/jpeg", "image/webp"].includes(s.media_type) ||
        typeof s.data !== "string" || !s.data) return null;
    count++;
    if (layout.length) layout.at(-1).ImageCount++;
    const bytes = Buffer.from(s.data, "base64");
    if (bytes.toString("base64") !== s.data) return null;
    hash.update(s.media_type).update("\0").update(createHash("sha256").update(bytes).digest());
    // Claude inserts a local source hint after each MCP image. Only skip
    // that generated hint. Never resolve or project the file path.
    const hint = parts[i + 1];
    if (tool && hint?.type === "text" &&
        /^\[Image: source: .+[/\\]tool-results[/\\]mcp-app-blob-[^/\\]+\]$/.test(hint.text)) i++;
  }
  return { text, imageDigest: count ? hash.digest("hex") : undefined, layout: layout.length > 1 ? layout : undefined };
}

// Keep inspection separate from query, forkSession and MCP startup. Only
// return the matched suffix. Never pass through raw SDK messages or thinking.
async function inspect(req, history) {
  const evidence = { blocks: [] };
  const reply = { type: "inspection", session: req.Resume, inspection: evidence };
  const start = req.Last ? history.findIndex(m => m.type === "assistant" && m.uuid === req.Last) + 1 : 0;
  if (req.Last && !start) {
    // A compacted-away checkpoint permits rollback only. It tells us
    // nothing about completion or absence of the interrupted prompt.
    evidence.anchor = history.length > 0 && (await compactedPrefix(req)).length > 0;
    return reply;
  }
  evidence.anchor = true;
  if (!req.PromptID) return reply;
  if (start === history.length) {
    evidence.absent = !!req.Last;
    return reply;
  }
  const first = history[start];
  if (first.type !== "user" || first.uuid !== req.PromptID) return reply;
  const blocks = evidence.blocks;
  for (const m of history.slice(start)) {
    const content = m.message?.content;
    const parts = typeof content === "string" ? [{ type: "text", text: content }] : content;
    if (!Array.isArray(parts)) return reply;
    evidence.stop = "";
    if (m.type === "user" && parts[0]?.type === "text") {
      const user = inspectContent(parts);
      if (!user?.text || !m.uuid) return reply;
      blocks.push({ type: m === first ? "user" : "steer", id: m.uuid, ...user });
    } else if (m === first) {
      return reply;
    } else if (m.type === "user") {
      for (const part of parts) {
        // Interruption errors may be synthetic.
        if (part.type !== "tool_result") return reply;
        const value = part.content;
        const result = typeof value === "string" ? { text: value } : inspectContent(value, true);
        if (part.is_error || !result) evidence.partial = true;
        else blocks.push({ type: "tool_result", id: part.tool_use_id, ...result });
      }
    } else if (m.type === "assistant") {
      if (m.error || m.message.model === "<synthetic>") {
        evidence.partial = true;
        continue;
      }
      evidence.stop = m.message.stop_reason;
      for (const part of parts) {
        if (part.type === "text") blocks.push({ type: "text", text: part.text });
        else if (part.type === "tool_use") {
          blocks.push({ type: "tool_use", id: part.id, name: part.name, arguments: part.input });
        } else if (!["thinking", "redacted_thinking"].includes(part.type)) evidence.partial = true;
      }
    } else return reply;
  }
  const tail = history.at(-1);
  if (tail.type === "assistant" && evidence.stop === "end_turn" &&
      tail.message.content.some?.(part => part.type === "text" && part.text) &&
      tail.uuid && history.filter(m => m.uuid === tail.uuid).length === 1) {
    evidence.last = tail.uuid;
  }
  evidence.matched = true;
  return reply;
}

// Query the local summary while the input stream is still open. A missing
// control response must not hold up a successful answer indefinitely.
async function contextUsage(q) {
  let timeout;
  try {
    const summary = await Promise.race([
      q.getContextUsage({ detail: "summary" }),
      new Promise(resolve => { timeout = setTimeout(resolve, 1500); }),
    ]);
    if (!Number.isSafeInteger(summary?.totalTokens) || !Number.isSafeInteger(summary.rawMaxTokens)) return null;
    return {
      used: summary.totalTokens,
      window: summary.rawMaxTokens,
      threshold: summary.isAutoCompactEnabled === true && Number.isSafeInteger(summary.autoCompactThreshold)
        ? summary.autoCompactThreshold : null,
    };
  } catch {
    return null;
  } finally {
    clearTimeout(timeout);
  }
}

// Use the SDK's own reader over a temporary view. Never rewrite a transcript.
async function transcript(sessionId) {
  const rows = [];
  await importSessionToStore(sessionId, {
    async append(_, batch) {
      for (const row of batch) if (row.type !== "api-request-blob") rows.push(row);
    },
  }, { dir, includeSubagents: false });
  return rows;
}

function projectHistory(id, rows) {
  return getSessionMessages(id, { dir, sessionStore: { load: async () => rows } });
}

// Automatic compaction during the failed turn can hide the prior answer.
// Only trust an ancestor of the compact boundary, and require the SDK to
// resolve exactly that checkpoint as the tail of the original prefix.
async function compactedPrefix(req) {
  const rows = await transcript(req.Resume);
  const index = rows.findIndex(m => m.uuid === req.Last && !m.isSidechain);
  if (index < 0) return [];
  const boundary = rows.findIndex((m, i) => i > index && !m.isSidechain &&
    m.type === "system" && m.subtype === "compact_boundary");
  if (boundary < 0) return [];
  let parent = rows[boundary].logicalParentUuid;
  for (let i = boundary - 1; parent && i > index; i--) {
    if (rows[i].uuid === parent && !rows[i].isSidechain) parent = rows[i].parentUuid;
  }
  if (parent !== req.Last) return [];
  const prefix = await projectHistory(req.Resume, rows.slice(0, index + 1));
  const tail = prefix.at(-1);
  return tail?.uuid === req.Last && tail.type === "assistant" ? prefix : [];
}

async function matchesFork(source, expected, id, fork) {
  if (source === id || !fork.at(-1)?.uuid || fork.length > expected.length) return false;
  const tail = fork.at(-1).uuid;
  const queuedIDs = new Map();
  if (fork.length < expected.length) {
    // Claude can retain a queued steer as an attachment but omit its
    // synthetic user row in the fork. Re-project only those exact entries
    // from the fork itself, preserving their position in its parent chain.
    const missing = new Set(expected.filter(m => m.type === "user" && m.isQueuedCommand).map(m => m.uuid));
    for (const m of fork) if (m.isQueuedCommand) missing.delete(m.uuid);
    if (missing.size !== expected.length - fork.length) return false;
    const rows = await transcript(id);
    for (const row of rows) {
      const a = row.attachment;
      if (row.type !== "attachment" || a?.type !== "queued_command" || !missing.has(a.source_uuid)) continue;
      if (row.forkedFrom?.sessionId !== source || row.isSidechain || !row.uuid) return false;
      queuedIDs.set(row.uuid, a.source_uuid);
      row.type = "user";
      row.isQueuedCommand = true;
      row.message = { role: "user", content: a.prompt };
    }
    if (queuedIDs.size !== missing.size) return false;
    fork = await projectHistory(id, rows);
  }
  return fork.length === expected.length && fork.at(-1).uuid === tail && expected.every((m, i) => {
    const copy = fork[i];
    return m.type === copy.type && !!m.isQueuedCommand === !!copy.isQueuedCommand &&
      (!m.isQueuedCommand || m.uuid === (queuedIDs.get(copy.uuid) ?? copy.uuid)) &&
      m.message?.content != null && isDeepStrictEqual(m.message.content, copy.message?.content);
  });
}

async function run(req) {
  if (req.Inspect) return inspect(req, await getSessionMessages(req.Resume, { dir }));
  const session = req.NativeID;
  if (req.Resume) {
    const history = await getSessionMessages(req.Resume, { dir });
    if (req.Rollback) {
      const index = history.findIndex(m => m.type === "assistant" && m.uuid === req.Last);
      if (!history.length) return { type: "lost" };
      // After a compaction the last messages can stay visible behind the summary.
      // The fork goes back to before it, so it must match the original prefix.
      let prefix = [];
      if (index < 0 || history.slice(0, index).some(m => m.isCompactSummary)) prefix = await compactedPrefix(req);
      if (!prefix.length && index >= 0) prefix = history.slice(0, index + 1);
      if (!prefix.length) return { type: "lost" };
      const { sessionId } = await forkSession(req.Resume, { dir, upToMessageId: req.Last });
      const fork = await getSessionMessages(sessionId, { dir });
      if (!await matchesFork(req.Resume, prefix, sessionId, fork))
        return { type: "lost" };
      return { type: "result", session: sessionId, last: fork.at(-1).uuid };
    }
    if (history.at(-1)?.uuid !== req.Last) return { type: "lost" };
  }

  const tools = req.Tools ?? [];
  const allowedTools = tools.map(t => wireName(t.Name));
  let release;
  const startedIds = new Set();
  const ready = new Promise(resolve => { release = resolve; });
  const effort = req.Settings?.Reasoning || undefined;
  const q = query({
    prompt: prompt(req.Input, req.Images, req.PromptID, ready, req.Parts),
    options: {
      pathToClaudeCodeExecutable: process.argv[2], cwd: dir,
      abortController: controller, model: req.Model, effort,
      systemPrompt: { type: "custom", prompt: req.Instructions, snapshot: false },
      // User text is never interpreted as a command.
      verbatimPrompts: true, persistSession: true,
      ...(req.Resume ? { resume: session } : { sessionId: session }),
      tools: [], allowedTools, strictMcpConfig: true,
      mcpServers: tools.length ? applicationTools(tools) : {},
      permissionMode: "dontAsk", permissionPrompts: "none",
      settingSources: [], settingsDelivery: "initialize",
      settings: { ...(req.Compaction?.ClaudeAutoCompactWindow ? { autoCompactWindow: req.Compaction.ClaudeAutoCompactWindow } : {}),
        fastMode: false, disableAllHooks: true, disableBundledSkills: true, autoMemoryEnabled: false },
    },
  });
  let initialized = false;
  let compacted = false;
  const progress = (stage, metadata) => {
    send({ type: "compaction", update: {
      stage,
      beforeTokens: metadata?.pre_tokens, afterTokens: metadata?.post_tokens,
    } });
  };
  let last, text, result, runUsage, rejected;
  try {
    const init = await q.initializationResult();
    // Standard speed only. An account default must not turn on anything else.
    if (init.fast_mode_state !== "off") return { type: "isolation" };
    const effective = {};
    const observe = event => {
      if (["low", "medium", "high", "xhigh", "max"].includes(event.effort))
        effective.Reasoning = event.effort;
      else if (event.effort === null) delete effective.Reasoning;
    };
    observe(init);
    const selected = init.models?.find(m => m.value === req.Model || m.resolvedModel === req.Model);
    if (!selected || selected.hidden) return { type: "model_unavailable" };
    if (effort && (selected.supportsEffort === false || !selected.supportedEffortLevels?.includes(effort)))
      return { type: "unsupported" };
    // The parent persists intent before the prompt stream can yield.
    await new Promise(resolve => { authorize = resolve; send({ type: "authorize" }); });
    authorize = undefined;
    release(true);
    for await (const event of q) {
      observe(event);
      if (event.session_id && event.session_id !== session) return { type: "isolation" };
      // A warning, a retry, or a transition to overage can precede success.
      // Only attach this evidence to a terminal rate-limit error.
      if (event.type === "rate_limit_event") {
        const info = event.rate_limit_info;
        rejected = info?.status === "rejected" ? info : undefined;
        continue;
      }
      if (event.type === "system" && event.subtype === "api_retry" && event.usage_limit) {
        rejected = { rateLimitType: event.usage_limit.rate_limit_type, resetsAt: event.usage_limit.resets_at };
      }
      if (event.type === "system" && event.subtype === "status" && event.status === "compacting" && !compacting) {
        progress("started");
        compacting = true;
      }
      if (event.type === "system" && event.subtype === "compact_boundary") {
        if (event.compact_metadata?.trigger !== "auto") return { type: "isolation" };
        if (!compacting) progress("started");
        progress("completed", event.compact_metadata);
        compacted = true;
        compacting = false;
      }
      if (event.type === "command_lifecycle" && event.state === "started") {
        if (event.session_id !== session || !event.command_uuid || startedIds.has(event.command_uuid))
          return { type: "isolation" };
        startedIds.add(event.command_uuid);
        if (event.command_uuid === req.PromptID) send({ type: "ready" });
        else {
          if (immediateID === event.command_uuid) immediateID = undefined;
          text = last = undefined;
          send({ type: "steered", id: event.command_uuid });
        }
      }
      if (event.type === "user" && Array.isArray(event.message?.content)) {
        for (const block of event.message.content) {
          if (block.type === "tool_result") activeTools.delete(block.tool_use_id);
        }
      }
      // Tool progress can carry the parent call ID. Only conversation
      // items with a parent ID would indicate an unexpected subagent.
      if (!["system", "assistant", "result"].includes(event.type)) continue;
      if ((event.type === "assistant" && event.parent_tool_use_id) ||
          (event.session_id && event.session_id !== session))
        return { type: "isolation" };
      if (event.type === "system" && event.subtype === "init") {
        if (event.permissionMode !== "dontAsk" || event.tools.length !== allowedTools.length ||
            allowedTools.some(name => !event.tools.includes(name))) return { type: "isolation" };
        initialized = true;
      }
      if (event.type === "assistant") {
        if (event.error === "rate_limit") {
          const window = rejected?.rateLimitType;
          const reset = rejected?.resetsAt;
          return { type: "limit", windowID: typeof window === "string" && /^[a-z0-9_]{1,64}$/.test(window) ? window : "",
            resetsAt: Number.isSafeInteger(reset) && reset > 0 && reset <= 253402300799 ? reset : 0 };
        }
        if (event.error === "authentication_failed") return { type: "login" };
        const refusal = { account_on_hold: "on_hold", verification_required: "unverified", oauth_org_not_allowed: "not_allowed" }[event.error];
        if (refusal) return { type: "refused", refusal };
        if (event.error) return { type: "failure" };
        rejected = undefined;
        if (!initialized) return { type: "isolation" };
        for (const block of event.message.content) {
          if (block.type === "tool_use") {
            if (!allowedTools.includes(block.name)) return { type: "isolation" };
            activeTools.add(block.id);
          }
          if (block.type === "text") {
            last = event.uuid;
            text = block.text;
            send({ type: "message", text });
          }
        }
      }
      if (event.type === "result") {
        // Before the first token, an immediate steer produces an error
        // result. After text starts, the same interruption can report success
        // with partial text. Neither is a final answer.
        const interrupted = event.terminal_reason === "aborted_streaming";
        if (waiting.size || activeTools.size || event.terminal_reason === "aborted_tools")
          return { type: "failure" };
        if (interrupted) {
          if (!immediateID || !["error_during_execution", "success"].includes(event.subtype))
            return { type: "failure" };
        } else if (!last || event.subtype !== "success" || event.is_error || event.result !== text) {
          return { type: "failure" };
        }
        // The runtime can skip a compaction if the prefix is too short.
        if (compacting) {
          progress("skipped");
          compacting = false;
        }
        // Check the interrupted command's UUIDs too. Its replacement must
        // still emit a separate start and matching result.
        const consumed = event.user_message_uuids ?? [event.user_message_uuid];
        if (!startedIds.size || consumed.length !== startedIds.size || [...startedIds].some((id, i) => id !== consumed[i]))
          return { type: "failure" };
        startedIds.clear();
        // The SDK reports usage per result, including all tool rounds in it.
        const totals = usage(event.usage);
        if (runUsage !== undefined && totals) {
          for (const key of Object.keys(totals))
            totals[key] = totals[key] == null || runUsage?.[key] == null ? null : totals[key] + runUsage[key];
        }
        runUsage = totals;
        if (interrupted) {
          result = undefined;
          send({ type: "boundary" });
          continue;
        }
        result = { type: "result", session, last, text, compacted, effectiveSettings: effective, totals: sessionUsage(event.modelUsage), usage: totals, context: await contextUsage(q) };
        send({ type: "boundary" });
      }
    }
  } finally {
    if (!result) controller.abort();
    release(false);
    if (!prompts.writableEnded) prompts.end();
    q.close();
  }
  if (!result || startedIds.size) return { type: "failure" };
  const history = await getSessionMessages(session, { dir });
  return history.at(-1)?.uuid === last ? result : { type: "lost" };
}
