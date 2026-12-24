// Package web embeds all HTML templates and static assets (HTMX, SSE extension,
// Gruvbox CSS, and keyboard navigation helpers) directly into the forge binary.
package web

import "embed"

//go:embed static/* templates/*.html templates/partials/*.html
var Assets embed.FS
