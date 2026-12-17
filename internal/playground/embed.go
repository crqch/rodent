package playground

import "embed"

// webFS embeds the entire local playground frontend: HTML, CSS, vanilla ES
// module JavaScript, SVG icon, and self-hosted fonts. No CDN or remote asset
// is ever referenced.
//
//go:embed web
var webFS embed.FS
