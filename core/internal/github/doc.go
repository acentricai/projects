// Package github connects the owner's GitHub account.
//
// Does: signs in, refreshes the token and lends it to commands.
// Owns: github.
// Not here: Git operations. Agents run those themselves.
package github
