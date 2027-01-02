// Package messages holds what people and agents write to each other.
//
// Does: stores messages and attachments, queues them for the recipient, and
// remembers what was read.
// Owns: messages, message_numbers, attachments, deliveries, reads.
// Not here: what a model saw or did (loop), and rules about who may write to
// whom (team).
package messages
