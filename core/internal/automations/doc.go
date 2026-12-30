// Package automations starts work at a time or after an event.
//
// Does: keeps timers, schedules, event triggers and webhooks, and fires each
// at most once.
// Owns: automations, triggers, firings.
// Not here: running the script (commands) and waking the agent (messages).
package automations
