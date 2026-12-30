// Package api is the contract of Core's HTTP API: the routes with who may call
// them, and the types of their requests and responses. Gateway and the system
// tests import it, and the web client gets TypeScript made from it (make types).
//
// Does: describes the API.
// Owns: the error codes and the names of object kinds.
// Not here: any behavior. Handlers are in core/internal/api.
//
// Each module has its own file here with its types and its routes, and one line
// in routes.go. Types use JSON names in snake_case. A field that may be missing
// has omitempty or omitzero.
package api
