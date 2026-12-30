// Package network connects the Machines of a project to each other.
//
// Does: exposes a port of one Machine to the others, and starts the service
// behind it.
// Owns: exposures.
// Not here: ports for the owner's browser. Those use an ordinary connection to
// the Machine.
package network
