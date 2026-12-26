//go:build uiapi

package web

import "embed"

const apiOnly = true

// В API-сборке нет встроенных шаблонов или статики.
var resources embed.FS
