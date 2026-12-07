package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/esm-dev/esm.sh/internal/npm"
	"github.com/esm-dev/esm.sh/internal/storage"
	"github.com/esm-dev/esm.sh/internal/website"
)

func (s *websiteServer) builtFile(ctx context.Context, release, name string, files map[string][]byte, version int) ([]byte, error) {
	source := files[name]
	if !website.NeedsBuild(name, source) {
		return source, nil
	}
	key := "website-builds/v2/" + strings.TrimPrefix(release, "websites/") + "/" + name
	unlock, err := s.locks.LockContext(ctx, key)
	if err != nil {
		return nil, err
	}
	defer unlock()
	f, _, err := s.storage.Get(key)
	if err == nil {
		defer f.Close()
		return io.ReadAll(f)
	}
	if !errors.Is(err, storage.ErrNotFound) {
		return nil, err
	}
	select {
	case treeShakeSema <- struct{}{}:
		defer func() { <-treeShakeSema }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	data, err := website.Build(ctx, name, files, version, website.TransformOptions{Minify: config.Minify}, loadWebsiteCompiler)
	if err != nil {
		return nil, err
	}
	if err = s.storage.PutContext(ctx, key, bytes.NewReader(data)); err != nil {
		return nil, err
	}
	return data, nil
}

func loadWebsiteCompiler(ctx context.Context, compiler, version, filename, code string) (string, string, error) {
	var out *LoaderOutput
	var err error
	switch compiler {
	case "svelte":
		out, err = transformSvelte(ctx, DefaultNpmRC(), version, filename, code)
	case "vue":
		out, err = transformVue(ctx, DefaultNpmRC(), version, filename, code)
	case "tailwindcss":
		npmrc := DefaultNpmRC()
		loader := generatedLoaderPath(npmrc, "tailwindcss@"+version+".js")
		err = doOnce(loader, func() error {
			if existsFile(loader) {
				return nil
			}
			ctx, release := withNpmPackageScope(ctx)
			defer release()
			if _, err := npmrc.installPackageContext(ctx, npm.Package{Name: "tailwindcss", Version: version}); err != nil {
				return err
			}
			wd := path.Join(npmrc.StoreDir(), "tailwindcss@"+version)
			return buildLoader(wd, website.TailwindLoader, loader)
		})
		if err != nil {
			return "", "", err
		}
		out, err = runLoaderContext(ctx, loader, filename, code)
	default:
		return "", "", fmt.Errorf("unknown compiler %q", compiler)
	}
	if err != nil {
		return "", "", err
	}
	return out.Lang, out.Code, nil
}
