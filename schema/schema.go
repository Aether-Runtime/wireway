// Package schema exports the machine-readable contracts.
package schema

import "embed"

//go:embed *.json
var FS embed.FS
