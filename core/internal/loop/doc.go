// Package loop runs agents.
//
// Does: keeps the inputs of each agent, starts and settles its turns, steers,
// waits, recovers after a crash and writes the transcript.
// Owns: inputs, turns, transcript, waits, repairs, boundaries.
// Not here: what the tools of an agent do. They are given to Run.
// Conversations between people and agents are in messages.
package loop
