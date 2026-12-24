package server

import (
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/esm-dev/esm.sh/internal/npm"
	"github.com/ije/gox/set"
	"github.com/ije/gox/utils"
)

type BuildArgs struct {
	Alias             map[string]string
	Deps              map[string]string
	External          set.ReadOnlySet[string]
	Conditions        []string
	KeepNames         bool
	IgnoreAnnotations bool
	ExternalRequire   bool
}

func decodeBuildArgs(argsString string) (args BuildArgs, err error) {
	s, err := atobUrl(strings.TrimPrefix(argsString, "X-"))
	if err == nil {
		args = BuildArgs{}
		for p := range strings.SplitSeq(s, "\n") {
			if strings.HasPrefix(p, "a") {
				args.Alias = map[string]string{}
				for p := range strings.SplitSeq(p[1:], ",") {
					name, to := utils.SplitByFirstByte(p, ':')
					name = strings.TrimSpace(name)
					to = strings.TrimSpace(to)
					if name != "" && to != "" {
						args.Alias[name] = to
					}
				}
			} else if strings.HasPrefix(p, "d") {
				deps := map[string]string{}
				for p := range strings.SplitSeq(p[1:], ",") {
					pkgName, pkgVersion, _ := splitEsmPath(p)
					deps[pkgName] = pkgVersion
				}
				args.Deps = deps
			} else if strings.HasPrefix(p, "e") {
				args.External = *set.NewReadOnly(strings.Split(p[1:], ",")...)
			} else if strings.HasPrefix(p, "c") {
				args.Conditions = append(args.Conditions, strings.Split(p[1:], ",")...)
			} else {
				switch p {
				case "r":
					args.ExternalRequire = true
				case "k":
					args.KeepNames = true
				case "i":
					args.IgnoreAnnotations = true
				}
			}
		}
	}
	return
}

func encodeBuildArgs(args BuildArgs, isDts bool) string {
	lines := []string{}
	if len(args.Alias) > 0 {
		var ss sort.StringSlice
		for from, to := range args.Alias {
			ss = append(ss, fmt.Sprintf("%s:%s", from, to))
		}
		if len(ss) > 0 {
			ss.Sort()
			lines = append(lines, fmt.Sprintf("a%s", strings.Join(ss, ",")))
		}
	}
	if len(args.Deps) > 0 {
		var ss sort.StringSlice
		for name, version := range args.Deps {
			ss = append(ss, fmt.Sprintf("%s@%s", name, version))
		}
		if len(ss) > 0 {
			ss.Sort()
			lines = append(lines, fmt.Sprintf("d%s", strings.Join(ss, ",")))
		}
	}
	if args.External.Len() > 0 {
		var ss sort.StringSlice
		for _, name := range args.External.Values() {
			ss = append(ss, name)
		}
		if len(ss) > 0 {
			ss.Sort()
			lines = append(lines, fmt.Sprintf("e%s", strings.Join(ss, ",")))
		}
	}
	if len(args.Conditions) > 0 {
		var ss sort.StringSlice
		for _, name := range args.Conditions {
			ss = append(ss, name)
		}
		if len(ss) > 0 {
			ss.Sort()
			lines = append(lines, fmt.Sprintf("c%s", strings.Join(ss, ",")))
		}
	}
	if !isDts {
		if args.ExternalRequire {
			lines = append(lines, "r")
		}
		if args.KeepNames {
			lines = append(lines, "k")
		}
		if args.IgnoreAnnotations {
			lines = append(lines, "i")
		}
	}
	if len(lines) > 0 {
		return btoaUrl(strings.Join(lines, "\n"))
	}
	return ""
}

// resolveBuildArgs resolves `alias`, `deps`, `external` of the build args
func resolveBuildArgs(ctx context.Context, npmrc *NpmRC, installDir string, args *BuildArgs, esm EsmPath) error {
	if len(args.Alias) == 0 && len(args.Deps) == 0 && args.External.Len() == 0 {
		return nil
	}
	var deps map[string]bool
	var visit func(npm.Package) error
	visit = func(pkg npm.Package) error {
		if deps[pkg.Name] {
			return nil
		}
		var p *npm.PackageJSON
		var err error
		filename := path.Join(installDir, "node_modules", pkg.Name, "package.json")
		defer useNpmPackageDir(ctx, path.Dir(filename))()
		if _, overridden := args.Deps[pkg.Name]; !overridden && existsFile(filename) {
			var raw npm.PackageJSONRaw
			if err := utils.ParseJSONFile(filename, &raw); err != nil {
				return err
			}
			p = raw.ToNpmPackage()
		} else if pkg.Github || pkg.PkgPrNew {
			if pkg.Github {
				if err := pinGhDependency(ctx, &pkg); err != nil {
					return err
				}
			}
			p, err = npmrc.installPackageContext(ctx, pkg)
		} else {
			p, err = npmrc.getPackageInfoContext(ctx, pkg.Name, pkg.Version)
		}
		if err != nil {
			return err
		}

		if pkg.Name == esm.PkgName {
			// Skip the tree when every argument refers to a direct dependency.
			deps = make(map[string]bool, len(p.Dependencies)+len(p.PeerDependencies))
			for name := range p.Dependencies {
				deps[name] = true
			}
			for name := range p.PeerDependencies {
				deps[name] = true
			}
			direct := true
			for name := range args.Alias {
				direct = direct && deps[name]
			}
			for name := range args.Deps {
				direct = direct && deps[name]
			}
			for _, name := range args.External.Values() {
				pkgName := toPackageName(name)
				direct = direct && (deps[pkgName] || strings.HasPrefix(name, "node:") || pkgName == esm.PkgName && esm.SubPath != "")
			}
			if direct {
				return nil
			}
			clear(deps)
		}

		deps[pkg.Name] = true
		children := p.Dependencies
		if len(children) == 0 {
			children = p.PeerDependencies
		} else if len(p.PeerDependencies) > 0 {
			children = make(map[string]string, len(p.Dependencies)+len(p.PeerDependencies))
			maps.Copy(children, p.Dependencies)
			maps.Copy(children, p.PeerDependencies)
		}
		for name, version := range children {
			if override, ok := args.Deps[name]; ok {
				version = override
			}
			dep, err := npm.ResolveDependencyVersion(version)
			if err != nil || dep.Name == "" {
				dep = npm.Package{Name: name, Version: version}
			}
			if err := visit(dep); err != nil {
				return err
			}
		}
		return nil
	}
	if err := visit(esm.Package()); err != nil {
		return err
	}
	if len(args.Alias) > 0 {
		alias := map[string]string{}
		for from, to := range args.Alias {
			if deps[from] {
				alias[from] = to
			}
		}
		for from, to := range alias {
			pkgName := toPackageName(to)
			if pkgName == esm.PkgName {
				delete(alias, from)
			} else {
				deps[pkgName] = true
			}
		}
		args.Alias = alias
	}
	if len(args.Deps) > 0 {
		depsArg := map[string]string{}
		// Some packages only name the dependency in a subpath, such as htm/preact.
		subPath := strings.Split(esm.SubPath, "/")
		for name, version := range args.Deps {
			if name != esm.PkgName && deps[name] || esm.SubPath != "" && slices.Contains(subPath, name) {
				depsArg[name] = version
			}
		}
		args.Deps = depsArg
	}
	if args.External.Len() > 0 {
		external := make([]string, 0, args.External.Len())
		for _, name := range args.External.Values() {
			if isNodeBuiltinSpecifier(name) {
				external = append(external, name)
				continue
			}
			namespace := strings.TrimSuffix(name, "/*")
			isNamespace := strings.HasPrefix(namespace, "@") && !strings.Contains(namespace[1:], "/")
			if isNamespace {
				// Add all packages from this namespace that are in deps
				for dep := range deps {
					if strings.HasPrefix(dep, namespace+"/") {
						external = append(external, dep)
					}
				}
				// Also keep the namespace itself in external for pattern matching
				external = append(external, name)
				continue
			}
			pkgName := toPackageName(name)
			if pkgName == esm.PkgName && esm.SubPath != "" {
				external = append(external, name)
				continue
			}
			if pkgName != esm.PkgName && deps[pkgName] {
				external = append(external, name)
			}
		}
		args.External = *set.NewReadOnly(external...)
	}
	return nil
}
