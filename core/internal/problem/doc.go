// Package problem is how modules tell a caller what went wrong.
//
// Does: sorts errors into the few kinds a caller can act on.
// Owns: the kinds.
// Not here: HTTP status codes (api), and errors nobody expects. Return those
// as they are.
package problem
