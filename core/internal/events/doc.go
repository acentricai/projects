// Package events records what happened, for two different readers.
//
// Does: keeps the project journal that agents and automations read, and the
// numbers that tell screens what to read again.
// Owns: journal, changes. Later also work and outages, from which working,
// idle and outage events are made.
// Not here: the changed objects themselves, and notices to agents.
package events
