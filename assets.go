// Package viewer exposes the portable viewer templates to the Go exporter.
package viewer

import "embed"

// Templates contains the same source templates as the browser-only edition.
//
//go:embed templates/pre.html templates/post.html
var Templates embed.FS

// Resources is bundled documentation and output schemas, available offline.
//
//go:embed docs/cli/*.md schemas/*.schema.json
var Resources embed.FS
