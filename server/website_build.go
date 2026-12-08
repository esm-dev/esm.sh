package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	"github.com/esm-dev/esm.sh/internal/npm"
	"github.com/esm-dev/esm.sh/internal/storage"
	"github.com/esm-dev/esm.sh/internal/website"
	"github.com/hashicorp/golang-lru/v2/expirable"
)

// [warning] releases are immutable, so a source error would fail again; do not rerun it on every request.
var websiteBuildErrors = expirable.NewLRU[string, error](4096, nil, 10*time.Minute)

func (s *websiteServer) builtFile(ctx context.Context, release, name string, files map[string][]byte, version int) ([]byte, error) {
	source := files[name]
	if !website.NeedsBuild(name, source, version) {
		return source, nil
	}
	key := "website-builds/v4/" + strings.TrimPrefix(release, "websites/") + "/" + name
	// build outputs are immutable, so read them before taking the lock and again after it
	for locked := false; ; locked = true {
		if err, ok := websiteBuildErrors.Get(key); ok {
			return nil, err
		}
		f, _, err := s.storage.Get(key)
		if err == nil {
			defer f.Close()
			return io.ReadAll(f)
		}
		if !errors.Is(err, storage.ErrNotFound) {
			return nil, err
		}
		if locked {
			break
		}
		unlock, err := s.locks.LockContext(ctx, key)
		if err != nil {
			return nil, err
		}
		defer unlock()
	}
	data, err := website.Build(ctx, name, files, version, website.TransformOptions{Minify: config.Minify}, loadWebsiteCompiler)
	if err != nil {
		// [warning] compiler setup and loader failures may be transient, cache only source errors.
		if errors.As(err, new(website.CompileError)) {
			websiteBuildErrors.Add(key, err)
		}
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
			return buildLoader(wd, website.TailwindLoader, loader, "@jridgewell/gen-mapping")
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
