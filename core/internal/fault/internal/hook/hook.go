// Package hook lets only fault and faulttest reach the armed function.
package hook

import "sync/atomic"

var Armed atomic.Pointer[func(point string)]
