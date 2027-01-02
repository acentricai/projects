// Package machines holds the Machines that agents work on.
//
// Does: reserves, sets up, wakes, puts to sleep and removes Machines, and
// builds templates. The place supplies the Machine.
// Owns: machines, machine_defaults, templates.
// Not here: connections and keys (hosts), and commands of agents (commands).
package machines
