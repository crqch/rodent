// Package lab embeds the default rodent topology manifest so the binary is
// self-contained.
package lab

import _ "embed"

//go:embed agentnet.net
var DefaultManifest string
