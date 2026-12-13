// Package web holds the browser UI, embedded into the hackl binary. It is
// plain JavaScript with markdown-it and KaTeX vendored, so building Hackl
// needs no JavaScript toolchain.
package web

import "embed"

// FS is the UI's files.
//
//go:embed index.html main.css main.js markdown.js markdown.css vendor
var FS embed.FS
