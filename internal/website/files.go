package website

import (
	"io/fs"
	"path"
	"strings"

	"github.com/esm-dev/esm.sh/internal/npm"
)

func IsModule(ext string) bool {
	switch ext {
	case ".js", ".mjs", ".jsx", ".ts", ".tsx", ".vue", ".svelte":
		return true
	}
	return false
}

func Supported(name string) bool {
	ext := path.Ext(name)
	return IsModule(ext) || ext == ".css" || len(ext) > 1 && npm.AssetExts[ext[1:]]
}

func validName(name string) bool {
	return fs.ValidPath(name) && !strings.ContainsAny(name, "\\:\x00") && !strings.Contains("/"+name, "/.")
}
