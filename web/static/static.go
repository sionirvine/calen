// Package static holds the web page, compiled into the binary.
package static

import "embed"

//go:embed *
var Files embed.FS
