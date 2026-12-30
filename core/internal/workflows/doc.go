// Package workflows combines modules into operations that succeed or fail
// together.
//
// Does: creates and removes projects and members, sends messages with a model
// change, archives and reopens, changes grants and removes accounts, each in
// one transaction.
// Owns: nothing. The architecture check allows no SQL, no goroutines and no
// package variables here.
// Not here: rules about a single module. They belong to that module.
package workflows
