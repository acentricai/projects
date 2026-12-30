package claude

import (
	"errors"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
)

// A native fork can omit a queued message from its public view. Its exact
// contents must still be present in the fork, in the right position.
func TestVerifyFork(t *testing.T) {
	p := bridgeFixture(t, `
const mode = process.env.FORK_CASE;
const prompt = { type: "user", uuid: "p", message: { content: "question" } };
const queued = { type: "user", uuid: "q", isQueuedCommand: true, message: { content: "steer" } };
const answer = { type: "assistant", uuid: "a", message: { content: [{ type: "text", text: "answer" }] } };
const last = { ...answer, uuid: "new" };
const copy = { ...prompt, uuid: "c" };
const raw = { type: "attachment", uuid: "r", forkedFrom: { sessionId: "src" },
  attachment: { type: "queued_command", source_uuid: "q", prompt: "steer" } };
exports.query = () => { throw Error("unexpected inference"); };
exports.forkSession = () => ({ sessionId: "dst" });
exports.getSessionMessages = async (id, {sessionStore}) => {
  if (sessionStore) return (await sessionStore.load()).filter(m => m.type !== "attachment");
  if (id === "src") return [prompt, queued, answer, { ...prompt, uuid: "interrupted" }];
  if (mode === "changed prompt") return [{...copy, message:{content:"different"}}, queued, last];
  if (mode === "extra") return [copy, queued, last, last];
  if (mode === "ordinary") return [copy, queued, last];
  return [copy, last];
};
exports.importSessionToStore = async (id, store) => {
  if (id !== "dst") throw Error("unexpected source");
  if (mode === "wrong session") raw.forkedFrom.sessionId = "other";
  if (mode === "changed steer") raw.attachment.prompt = "different";
  if (mode === "wrong id") raw.attachment.source_uuid = "other";
  if (mode === "missing") return store.append({}, [copy, last]);
  if (mode === "reordered") return store.append({}, [raw, copy, last]);
  await store.append({}, [copy, raw]);
  await store.append({}, [last]);
};`)
	env := p.env
	for _, name := range []string{"ordinary", "retained", "missing", "changed steer", "changed prompt", "wrong session", "wrong id", "reordered", "extra"} {
		t.Run(name, func(t *testing.T) {
			p.env = append(env, "FORK_CASE="+name)
			result, err := p.run(t.Context(), request{Resume: "src", Last: "a", Rollback: true}, nil)
			if name == "ordinary" || name == "retained" {
				if err != nil || result.Session != "dst" || result.Last != "new" {
					t.Fatal(result, err)
				}
			} else if !errors.Is(err, provider.ErrSessionLost) {
				t.Fatal(result, err)
			}
		})
	}
}

// Compaction can leave only the summary visible, or also the last messages before
// it. An earlier answer is eligible for rollback only when the boundary descends
// from it, and then the fork has what the summary replaced.
func TestHiddenCheckpoint(t *testing.T) {
	p := bridgeFixture(t, `
const mode = process.env.ANCESTRY;
const answer = { type: "assistant", uuid: "a", message: { content: "stored" } };
const prompt = { type: "user", uuid: "p", parentUuid: "a", message: { content: "interrupted" } };
const boundary = { type: "system", subtype: "compact_boundary", logicalParentUuid: mode === "unrelated" ? "unrelated" : "p" };
const summary = { type: "user", uuid: "s", isCompactSummary: true, message: { content: "summary" } };
const first = { type: "user", uuid: "f", message: { content: "first" } };
exports.importSessionToStore = (_, store) => store.append({}, [first, answer, prompt, boundary]);
exports.getSessionMessages = async (id, {sessionStore}) => {
  if (sessionStore) return sessionStore.load();
  if (id === "src") return mode === "preserved" ? [summary, answer, prompt] : [summary];
  return [{...first, uuid:"copy"}, {...answer, uuid:"new"}];
};
exports.forkSession = (id, opts) => {
  if (id !== "src" || opts.upToMessageId !== "a" || mode === "unrelated") throw Error("wrong fork");
  return {sessionId: "dst"};
};
exports.query = () => { throw Error("unexpected inference"); };`)
	env := p.env
	for _, mode := range []string{"ancestor", "preserved", "unrelated"} {
		t.Run(mode, func(t *testing.T) {
			p.env = append(env, "ANCESTRY="+mode)
			report, err := p.run(t.Context(), request{Resume: "src", Last: "a", PromptID: "p", Inspect: true}, nil)
			if err != nil || report.Inspection == nil || report.Inspection.Anchor != (mode != "unrelated") || report.Inspection.Absent || report.Inspection.Matched != (mode == "preserved") {
				t.Fatal(err, report.Inspection)
			}
			fork, err := p.run(t.Context(), request{Resume: "src", Last: "a", Rollback: true}, nil)
			if mode != "unrelated" {
				if err != nil || fork.Last != "new" {
					t.Fatal(err, fork.Last)
				}
			} else if !errors.Is(err, provider.ErrSessionLost) {
				t.Fatal(err)
			}
		})
	}
}
