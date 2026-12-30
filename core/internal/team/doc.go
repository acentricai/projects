// Package team says who exists and what they may do.
//
// Does: keeps the owner, projects, members, subagents, their assignments and
// grants, and answers who is calling and whom they may reach.
// Owns: owner, projects, members, agents, grants.
// Not here: running agents (loop), and operations that change other modules
// too (workflows).
package team
