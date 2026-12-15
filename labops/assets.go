// Package assets embeds the existing UI bundle and gateway bootstrap.
package assets

import "embed"

//go:embed ui/dist/index.html ui/dist/assets/*
var UI embed.FS

//go:embed bootstrapconfig.yaml
var Bootstrap []byte
