// Package places is where the Machines of members come from: somebody's computer,
// or an account at a service for sandboxes.
//
// Does: says what Core needs from a place, in seven operations. Each kind of
// place is a subpackage that implements them, and package placestest has the
// tests that all of them pass, and stand-ins for the tests of other modules.
// Owns: no tables yet.
// Not here: which member works on which Machine (machines), who may use a place
// (team), and the connection to our program on a Machine (hosts).
package places
