// Package app builds and starts Core.
//
// Does: opens the database, constructs the modules from the bottom up,
// connects the functions that call upward, and starts the workers in order.
// Owns: operator.sock and the command "core pair".
// Not here: any decision about the product.
package app
