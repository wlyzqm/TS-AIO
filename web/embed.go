package web

import (
	"embed"
	"io/fs"
)

//go:embed dist
var assets embed.FS

func Files() fs.FS { sub, _ := fs.Sub(assets, "dist"); return sub }
