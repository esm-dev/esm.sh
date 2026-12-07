package web

import "embed"

//go:embed internal
var efs embed.FS

//go:embed internal/tsx.js
var tsxLoader string
