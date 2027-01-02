// Package gateway is the door for browsers.
//
// Does: pairs browsers, checks where a request comes from and who sends it, serves the
// web client and previews, and passes the browser routes of core/api on. The work is in
// the packages below it: devices, previews and server.
// Owns: the tables devices, pairing_keys, removed_devices and previews.
// Not here: anything about projects, members or Machines. It uses no other module than
// store. What it needs of them it asks for through the routes of core/api, like a
// program outside Core, and app gives it the HTTP handler for that.
package gateway

import (
	"embed"

	"github.com/acentricai/projects/core/internal/store"
)

//go:embed schema
var files embed.FS

var Schema = store.Schema{Module: "gateway", Files: files}
