// Package loop runs agents.
//
// Does: keeps the inputs of each agent, starts and settles its turns, steers,
// waits, recovers after a crash, writes the transcript and moves a conversation to
// another account or model.
// Owns: loops, inputs, turns, transcript, waits, repairs, boundaries, archives.
// Not here: what the tools of an agent do. They are given to Run.
// Conversations between people and agents are in messages.
//
// The rule behind all of it: save the intent, act, save the result. A turn and its
// inputs are stored before the provider is called, an event before it is
// acknowledged, and a tool runs only after its call is stored. After a crash the
// loop looks at what happened and never repeats it.
//
// One message at a time is steered into a turn, and it belongs to that turn. After a
// cancellation the provider's checkpoint decides: a verified commit wins. The choice
// of a running turn is stored with the turn, apart from the next one. A message from
// a person or an agent continues a paused agent, a notice does not.
//
// No transaction and no lock spans a call to a provider, a tool or a wait, so a
// tool can call back into Core for the same agent. An agent belongs to one
// goroutine at a time, see slot.
package loop
