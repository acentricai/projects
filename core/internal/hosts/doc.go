// Package hosts knows the Host programs that may connect.
//
// Does: enrolls Hosts, keeps their keys and live sessions, installs and
// updates the Host program, and makes install links.
// Owns: hosts, install_links, and the installed Host packages.
// Not here: Machines, their power and their setup (machines). A Host here is
// only a program with a key.
package hosts
