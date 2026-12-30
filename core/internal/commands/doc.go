// Package commands runs commands on Machines, each at most once.
//
// Does: records a command, sends it once, watches it, stops it and delivers
// its result. Subpackage bash prepares and presents the commands of agents.
// Owns: commands and command_numbers.
// Not here: who may run a command (team), and what the result means to an
// agent (loop).
package commands
