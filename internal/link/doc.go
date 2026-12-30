// Package link is what Core and the Host program share: the operations of a
// Machine, and later the identity, the transport and the messages between them.
//
// Does: names the operations and checks their values.
// Owns: nothing stored.
// Not here: who may use a Machine, and anything about agents.
//
// Cancelling a context interrupts pending operations and reads of files and
// output. Open terminals and port connections stay until closed or disconnected.
package link
