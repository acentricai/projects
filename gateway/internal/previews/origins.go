// Package previews shows web servers on the members' Machines to paired browsers.
//
// Does: gives every project, Machine and port a hostname of its own, lets a browser
// in with a ticket and then a cookie, and passes its requests to the port.
// Owns: the table previews.
// Not here: who is paired (devices), and which Machine a member has. Core checks
// that for every connection.
//
// What a preview shows is not trusted. It may be anything that runs on a Machine. It
// must not see a secret of Gateway, and not get at another preview or at Core.
//
// One limit is accepted. A page that knows the hostname of another open preview can
// load it in a frame or a window. It cannot read the answer, but the program there
// gets this GET with the browser's access. For Gateway it looks just like the frame
// of the web client. Hostnames are no secret, because certificates are public. A page
// can also set a cookie for all previews, as for any site with subdomains, and the
// programs there receive it. They must not trust a cookie only because it is there.
//
// A browser opens one in three steps:
//
//  1. POST /v1/projects/{project}/members/{member}/previews with {"port": 3000}. Gateway answers
//     it itself, with {"origin": "https://p-….preview.HOST", "ticket": "…"}.
//     While waiting for a certificate, it answers 202 {"preparing":"…"} instead.
//     Repeat step 1 with that field alongside port. Only 200 gives an origin.
//  2. POST {origin}/.well-known/projects-preview with the ticket as the body and with
//     credentials. The answer 204 sets a cookie for this origin.
//  3. Load the origin in a frame.
package previews

import (
	"net/netip"
	"net/url"
)

// Origins matches the origins of all previews in a Content-Security-Policy, for a web
// client at this origin. It is empty if there are none. An IP address has no
// subdomains, and without HTTPS a browser takes a preview on localhost for another
// site, and keeps its cookie out of the frame.
func Origins(client *url.URL) string {
	if _, err := netip.ParseAddr(client.Hostname()); err == nil || client.Scheme != "https" {
		return ""
	}
	return originOf(client, "*")
}

func originOf(client *url.URL, label string) string {
	return "https://" + label + ".preview." + client.Host
}
