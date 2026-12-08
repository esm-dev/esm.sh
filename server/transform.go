package server

import (
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/esm-dev/esm.sh/internal/importmap"
	"github.com/esm-dev/esm.sh/internal/npm"
	"github.com/esm-dev/esm.sh/internal/website"
	esbuild "github.com/ije/esbuild-internal/api"
)

type TransformOptions = website.TransformOptions
type TransformOutput = website.TransformOutput

type ResolvedTransformOptions struct {
	TransformOptions
	importMap *importmap.ImportMap
}

func transform(options *ResolvedTransformOptions) (*TransformOutput, error) {
	target := esbuild.ESNext
	if options.Target != "" {
		var ok bool
		if target, ok = targets[options.Target]; !ok {
			return nil, errors.New("invalid target")
		}
	}
	return website.Transform(options.TransformOptions, options.importMap, 0, target)
}

// `?exports` runs on the request goroutine, limit the concurrent esbuild runs
var treeShakeSema = make(chan struct{}, runtime.NumCPU())

// treeShake tree-shakes the given javascript code with the given exports.
func treeShake(npmrc *NpmRC, pkg npm.Package, code []byte, exports []string, target esbuild.Target) ([]byte, error) {
	treeShakeSema <- struct{}{}
	defer func() { <-treeShakeSema }()
	input := &esbuild.StdinOptions{
		Contents: fmt.Sprintf(`export { %s } from '.';`, strings.Join(exports, ", ")),
		Loader:   esbuild.LoaderJS,
	}
	installPackage := sync.OnceValues(func() (*npm.PackageJSON, error) {
		return npmrc.installPackage(pkg)
	})
	plugins := []esbuild.Plugin{
		{
			Name: "tree-shaking",
			Setup: func(build esbuild.PluginBuild) {
				build.OnResolve(esbuild.OnResolveOptions{Filter: ".*"}, func(args esbuild.OnResolveArgs) (esbuild.OnResolveResult, error) {
					if args.Path == "." {
						return esbuild.OnResolveResult{Path: ".", Namespace: "memory", PluginData: code}, nil
					}
					sideEffects := esbuild.SideEffectsTrue
					if isRelPathSpecifier(args.Path) {
						pkgJson, err := installPackage()
						if err != nil {
							return esbuild.OnResolveResult{}, err
						}
						if pkgJson.SideEffectsFalse {
							sideEffects = esbuild.SideEffectsFalse
						}
					}
					return esbuild.OnResolveResult{SideEffects: sideEffects, External: true}, nil
				})
				build.OnLoad(esbuild.OnLoadOptions{Filter: ".*", Namespace: "memory"}, func(args esbuild.OnLoadArgs) (esbuild.OnLoadResult, error) {
					contents := string(args.PluginData.([]byte))
					return esbuild.OnLoadResult{Contents: &contents}, nil
				})
			},
		},
	}
	ret := esbuild.Build(esbuild.BuildOptions{
		Stdin:             input,
		Bundle:            true,
		Format:            esbuild.FormatESModule,
		Target:            target,
		Platform:          esbuild.PlatformBrowser,
		MinifyWhitespace:  config.Minify,
		MinifyIdentifiers: config.Minify,
		MinifySyntax:      config.Minify,
		Outdir:            "/esbuild",
		Write:             false,
		Plugins:           plugins,
	})
	if len(ret.Errors) > 0 {
		return nil, errors.New(ret.Errors[0].Text)
	}
	return ret.OutputFiles[0].Contents, nil
}

// minify minifies the given javascript code.
func minify(code string, loader esbuild.Loader, target esbuild.Target) ([]byte, error) {
	ret := esbuild.Transform(code, esbuild.TransformOptions{
		Target:            target,
		Format:            esbuild.FormatESModule,
		Platform:          esbuild.PlatformBrowser,
		MinifyWhitespace:  true,
		MinifyIdentifiers: true,
		MinifySyntax:      true,
		LegalComments:     esbuild.LegalCommentsExternal,
		Loader:            loader,
	})
	if len(ret.Errors) > 0 {
		return nil, errors.New(ret.Errors[0].Text)
	}
	return slices.Concat(ret.LegalComments, ret.Code), nil
}
