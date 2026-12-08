package server

import (
	"context"
	"errors"
	"fmt"
	"path"

	"github.com/esm-dev/esm.sh/internal/npm"
	"github.com/esm-dev/esm.sh/internal/website"
	"github.com/ije/gox/term"
)

func generatedLoaderPath(npmrc *NpmRC, name string) string {
	return path.Join(npmrc.StoreDir(), ".loaders", name)
}

func transformSvelte(ctx context.Context, npmrc *NpmRC, svelteVersion string, filename string, code string) (output *LoaderOutput, err error) {
	loaderExecPath := generatedLoaderPath(npmrc, "svelte@"+svelteVersion+".js")

	err = doOnce(loaderExecPath, func() (err error) {
		if !existsFile(loaderExecPath) {
			if DEBUG {
				fmt.Println(term.Dim("Compiling svelte loader..."))
			}
			err = compileSvelteLoader(ctx, npmrc, svelteVersion, loaderExecPath)
		}
		return
	})
	if err != nil {
		err = errors.New("failed to compile svelte loader: " + err.Error())
		return
	}

	return runLoaderContext(ctx, loaderExecPath, filename, code)
}

func compileSvelteLoader(ctx context.Context, npmrc *NpmRC, svelteVersion string, loaderExecPath string) (err error) {
	ctx, release := withNpmPackageScope(ctx)
	defer release()
	wd := path.Join(npmrc.StoreDir(), "svelte@"+svelteVersion)

	// install svelte and its dependencies
	p, err := npmrc.installPackageContext(ctx, npm.Package{Name: "svelte", Version: svelteVersion})
	if err != nil {
		return
	}
	err = npmrc.installDependenciesContext(ctx, wd, p, false, nil)
	if err != nil {
		return
	}

	err = buildLoader(wd, website.SvelteLoader, loaderExecPath)
	return
}

func transformVue(ctx context.Context, npmrc *NpmRC, vueVersion string, filename string, code string) (output *LoaderOutput, err error) {
	loaderVersion := "1.0.1" // @esm.sh/vue-compiler
	loaderExecPath := generatedLoaderPath(npmrc, "vue@"+vueVersion+"-"+loaderVersion+".js")

	err = doOnce(loaderExecPath, func() (err error) {
		if !existsFile(loaderExecPath) {
			if DEBUG {
				fmt.Println(term.Dim("Compiling vue loader..."))
			}
			err = compileVueLoader(ctx, npmrc, vueVersion, loaderVersion, loaderExecPath)
		}
		return
	})
	if err != nil {
		err = errors.New("failed to compile vue loader: " + err.Error())
		return
	}

	return runLoaderContext(ctx, loaderExecPath, filename, code)
}

func compileVueLoader(ctx context.Context, npmrc *NpmRC, vueVersion string, loaderVersion, loaderExecPath string) (err error) {
	ctx, release := withNpmPackageScope(ctx)
	defer release()
	wd := path.Join(npmrc.StoreDir(), "@vue/compiler-sfc@"+vueVersion)

	// install vue sfc compiler
	pkgJson, err := npmrc.installPackageContext(ctx, npm.Package{Name: "@vue/compiler-sfc", Version: vueVersion})
	if err != nil {
		return
	}
	err = npmrc.installDependenciesContext(ctx, wd, pkgJson, false, nil)
	if err != nil {
		return
	}
	err = npmrc.installDependenciesContext(ctx, wd, &npm.PackageJSON{Dependencies: map[string]string{"@esm.sh/vue-compiler": loaderVersion}}, false, nil)
	if err != nil {
		return
	}

	err = buildLoader(wd, website.VueLoader, loaderExecPath)
	return
}
