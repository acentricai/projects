// Package store is Core's database.
//
// Does: opens one private SQLite file for one process, runs one write at a
// time and remembers the results of requests.
// Owns: receipts, schema_files.
// Not here: the tables of other modules. Each module has its own schema files
// and queries.
package store
