package npm_replacements

import (
	"bytes"
	"embed"
	"errors"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"sync"

	esbuild "github.com/ije/esbuild-internal/api"
)

//go:embed src
var efs embed.FS

type NpmReplacement struct {
	ESM  []byte
	IIFE []byte
}

// Get returns the npm replacement by the given name.
func Get(name string) (NpmReplacement, bool) {
	ret, ok := replacements()[name]
	return ret, ok
}

var replacements = sync.OnceValue(func() map[string]NpmReplacement {
	regexpExportAsExpr := regexp.MustCompile(`([\w$]+) as ([\w$]+)`)
	modules := make(map[string]NpmReplacement)
	err := fs.WalkDir(efs, "src", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".mjs") {
			return err
		}
		sourceCode, err := efs.ReadFile(path)
		if err != nil {
			return err
		}
		ret := esbuild.Transform(string(sourceCode), esbuild.TransformOptions{
			Target:            esbuild.ES2022,
			Format:            esbuild.FormatESModule,
			Platform:          esbuild.PlatformBrowser,
			MinifyWhitespace:  true,
			MinifyIdentifiers: true,
			MinifySyntax:      true,
			Loader:            esbuild.LoaderJS,
		})
		if len(ret.Errors) > 0 {
			return errors.New(ret.Errors[0].Text)
		}
		specifier := strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(path, "src/"), ".mjs"), "/index")
		modules[specifier] = NpmReplacement{
			ESM:  ret.Code,
			IIFE: slices.Concat([]byte("(()=>{"), regexpExportAsExpr.ReplaceAll(bytes.ReplaceAll(bytes.TrimSpace(ret.Code), []byte("export{"), []byte("return{")), []byte("$2:$1")), []byte("})()")),
		}
		return nil
	})
	if err != nil {
		panic(err)
	}
	return modules
})
