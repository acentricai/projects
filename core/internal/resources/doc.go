// Package resources connects project members to external tool servers.
//
// Does: discovers tools, checks grants, dispatches calls and delivers revocations.
// Owns: registrations, private bearer tokens, grants and the revocation queue.
// Not here: identifying the calling process, or deciding project readiness.
package resources
