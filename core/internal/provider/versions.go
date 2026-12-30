package provider

// The provider programs Core runs. Every adapter refuses any other version, so
// what we test is what runs. This is the only place to change a version, except
// that claude/package.json and its lock file must agree with it.
//
// When you change ClaudeVersion, move the old package.json and lock file to
// claude/testdata/previous. TestUpgrade opens sessions with both versions.
//
// A new version must never lock out existing profiles or sessions. Don't put it
// into anything that is stored, compared or hashed for them.
//
// docs/provider-versions.md explains the current choice.
const (
	CodexVersion       = "0.180.0" // npm @openai/codex
	ClaudeVersion      = "0.3.358" // npm @anthropic-ai/claude-agent-sdk
	ClaudeMCPVersion   = "1.32.3"  // npm @modelcontextprotocol/sdk
	AntigravityVersion = "1.6.6"   // agy
)
