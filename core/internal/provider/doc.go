// Package provider is a conversation with an AI provider.
//
// Does: defines sessions, turns, steering, compaction, recovery, history
// transfer, sign-in and limits. Subpackages codex, claude and antigravity
// implement them, scripted plays a model for tests.
// Owns: the native files in the profile directory of an account. No tables.
// Not here: accounts, agents, and what a tool does.
package provider
