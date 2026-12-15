// Package docs holds the builder docs, embedded so the builder's MCP server
// can serve them to agents.
package docs

import "embed"

// Pages are embedded by pattern, not by name, so a new page is served
// without a code change.
//
//go:embed *.md */*.md
var Pages embed.FS
