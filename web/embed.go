// Package webassets embeds the templates and static files the server serves.
package webassets

import "embed"

// FS holds static/ and templates/.
//
//go:embed static templates
var FS embed.FS
