// Package commands runs commands on Machines, each at most once.
//
// Does: records a command, sends it once, watches it, stops it and delivers
// its result. Subpackage bash prepares and presents the commands of agents.
// Owns: commands and command_numbers.
// Not here: who may run a command (team), and what the result means to an
// agent (loop).
//
// The order in Start is what keeps a command from running twice. The Machine and
// the environment come first, outside the database. Then one transaction looks up
// the key again, checks the Machine and the caller, and stores the command with a
// new ID for the Host. Only the call that stored it sends it, once. From then on,
// and after every restart, Core only asks the Host about that ID.
//
// The same key means the same request if everything the caller chose is the same.
// Only a setup is compared by its Machine alone, because its script may change with a
// new Core while an attempt runs.
// The row keeps a digest of it, never the script, arguments, environment or stdin.
// What Core adds to the environment wins over the caller's, and the identity of the
// command wins over both, so no caller can pose as another command. A path is never
// put into shell source.
package commands
