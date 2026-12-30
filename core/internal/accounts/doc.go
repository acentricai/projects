// Package accounts holds the provider accounts of the owner.
//
// Does: signs in and out, lists models, reads usage and limits, and lends the
// provider of an account for a checked choice of model and settings.
// Owns: accounts, usage, and the private profile directories.
// Not here: who may use which account (team), and when an agent runs (loop).
package accounts
