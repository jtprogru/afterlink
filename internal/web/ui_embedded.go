//go:build !uiapi

package web

import "embed"

const apiOnly = false

//go:embed templates static
var resources embed.FS
