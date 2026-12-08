package website

import (
	"io/fs"
	"path"
	"strings"

	"github.com/esm-dev/esm.sh/internal/mime"
)

func IsModule(ext string) bool {
	switch ext {
	case ".js", ".mjs", ".jsx", ".ts", ".tsx", ".vue", ".svelte":
		return true
	}
	return false
}

func Supported(name string) bool {
	return IsModule(path.Ext(name)) || mime.GetContentType(name) != ""
}

func validName(name string) bool {
	return fs.ValidPath(name) && !strings.ContainsAny(name, "\\:\x00") && !strings.Contains("/"+name, "/.")
}
