package server

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/esm-dev/esm.sh/internal/npm"
	"github.com/hashicorp/golang-lru/v2/expirable"
	"github.com/ije/gox/term"
	"github.com/ije/gox/utils"
	"golang.org/x/sync/singleflight"
)

const (
	npmRegistry     = "https://registry.npmjs.org/"
	npmQueryTimeout = 30 * time.Second
	jsrRegistry     = "https://npm.jsr.io/"
	// the unpacked size does not bound the inodes taken by an archive of tiny files
	maxPackageEntries = 100000
)

var (
	defaultNpmRC       *NpmRC
	installLocks       sync.Map
	packumentCache     = expirable.NewLRU[string, *npm.PackageMetadata](64, nil, time.Minute)
	errPackageTooLarge = errors.New("package is too large")
)

const (
	versionRouteUnknown uint32 = iota
	versionRouteAvailable
	versionRouteUnavailable
)

type NpmRegistry struct {
	NpmRegistryConfig
	versionRoute     atomic.Uint32
	rateLimitedUntil atomic.Int64
}

type NpmRC struct {
	globalRegistry   *NpmRegistry
	scopedRegistries map[string]*NpmRegistry
	metadataLoads    singleflight.Group
}

func DefaultNpmRC() *NpmRC {
	if defaultNpmRC != nil {
		return defaultNpmRC
	}
	globalRegistry := &NpmRegistry{
		NpmRegistryConfig: NpmRegistryConfig{
			Registry:       config.NpmRegistry,
			BackupRegistry: config.NpmBackupRegistry,
			Token:          config.NpmToken,
			User:           config.NpmUser,
			Password:       config.NpmPassword,
		},
	}
	defaultNpmRC = &NpmRC{
		globalRegistry: globalRegistry,
		scopedRegistries: map[string]*NpmRegistry{
			"@jsr": {
				NpmRegistryConfig: NpmRegistryConfig{
					Registry: jsrRegistry,
				},
			},
		},
	}
	if len(config.NpmScopedRegistries) > 0 {
		for scope, reg := range config.NpmScopedRegistries {
			defaultNpmRC.scopedRegistries[scope] = &NpmRegistry{
				NpmRegistryConfig: reg,
			}
		}
	}
	return defaultNpmRC
}

func (rc *NpmRC) StoreDir() string {
	return filepath.Join(config.WorkDir, "npm")
}

func (npmrc *NpmRC) getRegistryByPackageName(packageName string) *NpmRegistry {
	if strings.HasPrefix(packageName, "@") {
		scope, _ := utils.SplitByFirstByte(packageName, '/')
		reg, ok := npmrc.scopedRegistries[scope]
		if ok {
			return reg
		}
	}
	return npmrc.globalRegistry
}

func (npmrc *NpmRC) getCachedPackageNotFound(pkg npm.Package) string {
	if npmrc == nil || negativeCache == nil {
		return ""
	}
	key := "404:"
	if !pkg.Github && !pkg.PkgPrNew {
		key += npmrc.getRegistryByPackageName(pkg.Name).Registry
		if message := negativeCache.get(key + pkg.Name + "@"); message != "" {
			return message
		}
		if message := negativeCache.get(key + pkg.Name + "@" + npm.NormalizePackageVersion(pkg.Version)); message != "" {
			return message
		}
	}
	return negativeCache.get(key + pkg.String() + "/install")
}

type npmRegistryError struct {
	status  int
	message string
}

func (e *npmRegistryError) Error() string { return e.message }

type packageMetadataResult struct {
	metadata *npm.PackageMetadata
	raw      *npm.PackageJSONRaw
}

func (npmrc *NpmRC) fetchPackageMetadataContext(ctx context.Context, pkgName string, version string, isWellknownVersion bool) (*npm.PackageMetadata, *npm.PackageJSONRaw, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	epoch := npmResolutionEpoch(pkgName).Load()
	key := fmt.Sprintf("%d:%s%s", epoch, npmrc.getRegistryByPackageName(pkgName).Registry, pkgName)
	if isWellknownVersion {
		key += "@" + version
	}
	result := npmrc.metadataLoads.DoChan(key, func() (any, error) {
		// One client's departure must not abort a registry fill shared by other callers.
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), npmQueryTimeout)
		defer cancel()
		metadata, raw, err := npmrc.fetchPackageMetadata(fetchCtx, pkgName, version, isWellknownVersion, epoch)
		return packageMetadataResult{metadata, raw}, err
	})
	select {
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	case result := <-result:
		if result.Err != nil {
			return nil, nil, result.Err
		}
		value := result.Val.(packageMetadataResult)
		return value.metadata, value.raw, nil
	}
}

func (npmrc *NpmRC) fetchPackageMetadata(ctx context.Context, pkgName string, version string, isWellknownVersion bool, epoch uint64) (*npm.PackageMetadata, *npm.PackageJSONRaw, error) {
	reg := npmrc.getRegistryByPackageName(pkgName)
	missingKey := "404:" + reg.Registry + pkgName + "@"
	if message := negativeCache.get(missingKey); message != "" {
		return nil, nil, errors.New(message)
	}

	header := http.Header{}
	if reg.Token != "" {
		header.Set("Authorization", "Bearer "+reg.Token)
	} else if reg.User != "" && reg.Password != "" {
		header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(reg.User+":"+reg.Password)))
	}

	packumentKey := npmrc.packumentKey(pkgName)
	var unlock func()
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	fetchClient := newFetchClient("esmd/"+VERSION, 15)
	retryTimes := 0
RETRY:
	// use backup registry if the global registry is rate limited
	useBackup := reg.BackupRegistry != "" && reg.isRateLimited()
	regUrlStr := reg.Registry
	if useBackup {
		regUrlStr = reg.BackupRegistry
	}
	// the probe result is kept per registry, so never use the version route of the backup registry
	useVersionRoute := isWellknownVersion && !useBackup && reg.isSupportVersionRoute(ctx, header)
	if !useVersionRoute && unlock == nil {
		// a packument can be huge, one fetch is shared by the range, tag and date lookups for a while
		var err error
		unlock, err = cacheMutex.LockContext(ctx, "packument:"+packumentKey)
		if err != nil {
			return nil, nil, err
		}
		if metadata, ok := packumentCache.Get(packumentKey); ok {
			// a cached packument may miss a version published just now, fetch it again
			if _, found := metadata.Versions[version]; found || !npm.IsExactVersion(version) {
				return metadata, nil, nil
			}
		}
	}
	regUrlStr += pkgName
	if useVersionRoute {
		regUrlStr += "/" + version
	}

	regUrl, err := url.Parse(regUrlStr)
	if err != nil {
		return nil, nil, err
	}

	if DEBUG {
		fmt.Println(term.Dim(fmt.Sprintf("Fetching %s...", regUrl.String())))
	}

	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	res, err := fetchClient.FetchWithContext(ctx, regUrl, header)
	if err != nil {
		if retryTimes < 3 {
			retryTimes++
			if sleepErr := sleepWithContext(ctx, time.Duration(retryTimes)*100*time.Millisecond); sleepErr != nil {
				return nil, nil, sleepErr
			}
			goto RETRY
		}
		return nil, nil, err
	}
	defer res.Body.Close()

	// a lagging backup mirror may miss a new package, so its 404 is not a "not found"
	if (res.StatusCode == 404 || res.StatusCode == 401 || res.StatusCode == 403) && !useBackup {
		if res.StatusCode == 404 && !useVersionRoute {
			cacheRegistryMiss(pkgName, epoch, missingKey, fmt.Sprintf("package '%s' not found", pkgName))
		}
		if isWellknownVersion && version != "latest" {
			return nil, nil, fmt.Errorf("version %s of '%s' not found", version, pkgName)
		} else {
			return nil, nil, fmt.Errorf("package '%s' not found", pkgName)
		}
	}

	if res.StatusCode == 429 && reg.BackupRegistry != "" && !useBackup {
		res.Body.Close()
		reg.hitRateLimit()
		goto RETRY
	}

	if res.StatusCode != 200 {
		// a lagging backup mirror is not the source of truth, its status must not drop a stale resolution
		if useBackup {
			return nil, nil, fmt.Errorf("%s: %s", regUrl.Hostname(), res.Status)
		}
		return nil, nil, &npmRegistryError{res.StatusCode, fmt.Sprintf("%s: %s", regUrl.Hostname(), res.Status)}
	}

	if useVersionRoute {
		var raw npm.PackageJSONRaw
		err = json.NewDecoder(res.Body).Decode(&raw)
		if err != nil {
			// the router caches an error starting with "invalid" as a permanent 400
			return nil, nil, fmt.Errorf("%s: bad response: %w", regUrl.Hostname(), err)
		}
		// the answer carries every key of the publisher's package.json, and the decoder
		// ignores the case of keys, so only a dist tag may take the version from it
		raw.Name = pkgName
		if npm.IsExactVersion(version) {
			raw.Version = version
		} else if !npm.IsExactVersion(raw.Version) {
			return nil, nil, fmt.Errorf("%s: bad version of '%s'", regUrl.Hostname(), pkgName)
		}
		return nil, &raw, nil
	}

	var metadata npm.PackageMetadata
	err = json.NewDecoder(res.Body).Decode(&metadata)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: bad response: %w", regUrl.Hostname(), err)
	}

	if len(metadata.Versions) == 0 {
		return nil, nil, fmt.Errorf("version %s of '%s' not found", version, pkgName)
	}

	release := lockNpmResolution(pkgName, true)
	if epoch == npmResolutionEpoch(pkgName).Load() {
		packumentCache.Add(packumentKey, &metadata)
	}
	release()
	return &metadata, nil, nil
}

func resolveSemverVersion(metadata *npm.PackageMetadata, version string) (string, error) {
CHECK:
	distVersion, ok := metadata.DistTags[version]
	if ok {
		_, ok := metadata.Versions[distVersion]
		if ok {
			return distVersion, nil
		}
	} else {
		if version == "latest" {
			return "", fmt.Errorf("version %s not found", version)
		}
		c, err := semver.NewConstraint(version)
		if err != nil {
			version = "latest"
			goto CHECK
		}
		var latest, deprecated *semver.Version
		includePrerelease := strings.ContainsRune(version, '-')
		for v := range metadata.Versions {
			if !includePrerelease && strings.ContainsRune(v, '-') {
				continue
			}
			sv, err := semver.NewVersion(v)
			if err == nil && c.Check(sv) && (latest == nil || sv.GreaterThan(latest)) {
				if message, _ := metadata.Versions[v].Deprecated.(string); message != "" {
					if deprecated == nil || sv.GreaterThan(deprecated) {
						deprecated = sv
					}
				} else {
					latest = sv
				}
			}
		}
		if latest == nil {
			latest = deprecated
		}
		if latest != nil {
			return latest.Original(), nil
		}
	}
	return "", fmt.Errorf("version %s not found", version)
}

func (npmrc *NpmRC) getPackageInfo(pkgName string, version string) (packageJson *npm.PackageJSON, err error) {
	return npmrc.getPackageInfoContext(context.Background(), pkgName, version)
}

func (npmrc *NpmRC) getPackageInfoContext(ctx context.Context, pkgName string, version string) (packageJson *npm.PackageJSON, err error) {
	if pkgName == "" {
		return nil, errors.New("package name is empty")
	}

	version = npm.NormalizePackageVersion(version)

	// don't cache the installed package.json: it has no `dist` field, and the store
	// may be purged before the cache expires, then the installer would fetch an empty tarball url
	if npm.IsExactVersion(version) {
		var raw npm.PackageJSONRaw
		if utils.ParseJSONFile(filepath.Join(npmrc.StoreDir(), pkgName+"@"+version, "node_modules", pkgName, "package.json"), &raw) == nil {
			useNpmPackage(ctx, pkgName+"@"+version)()
			// the store path names the package, not its package.json
			raw.Name, raw.Version = pkgName, version
			return raw.ToNpmPackage(), nil
		}
	}

	return npmrc.cachedResolution(ctx, pkgName, version, "npm:"+pkgName+"@"+version, func(ctx context.Context) (_ *npm.PackageJSONRaw, err error) {
		key := "404:" + npmrc.getRegistryByPackageName(pkgName).Registry + pkgName + "@"
		if message := negativeCache.get(key); message != "" {
			return nil, errors.New(message)
		}
		key += version
		if message := negativeCache.get(key); message != "" {
			return nil, errors.New(message)
		}
		epoch := npmResolutionEpoch(pkgName).Load()
		defer func() {
			if err != nil && strings.HasSuffix(err.Error(), " not found") {
				cacheRegistryMiss(pkgName, epoch, key, err.Error())
			}
		}()

		metadata, raw, err := npmrc.fetchPackageMetadataContext(ctx, pkgName, version, npm.IsExactVersion(version) || npm.IsDistTag(version))
		if err != nil {
			return nil, err
		}

		if raw != nil {
			return raw, nil
		}

		resolvedVersion, err := resolveSemverVersion(metadata, version)
		if err != nil {
			return nil, fmt.Errorf("version %s of '%s' not found", version, pkgName)
		}

		rawData, ok := metadata.Versions[resolvedVersion]
		if !ok {
			return nil, fmt.Errorf("version %s of '%s' not found", version, pkgName)
		}
		rawData.Name, rawData.Version = pkgName, resolvedVersion

		return &rawData, nil
	})
}

// invalidateDistTagCacheIfNewer drops the cached "latest" (and its 404)
// resolution of pkgName once a newer exact version has been built
// successfully, so the default (bare-name) URL follows it without waiting for
// the npm query cache TTL. Only call it after a build succeeds: replaying it
// at resolution time would keep forcing npm re-queries and could pin the
// default URL to a version whose build fails.
func invalidateDistTagCacheIfNewer(pkgName string, version string) {
	version = npm.NormalizePackageVersion(version)
	if !npm.IsExactVersion(version) || strings.ContainsRune(version, '-') {
		return
	}
	key := DefaultNpmRC().resolutionFreshKey(pkgName, "npm:"+pkgName+"@latest")
	v, _ := getCacheItem(key)
	latest, ok := v.(*npm.PackageJSON)
	if !ok || !semverLessThan(latest.Version, version) {
		return
	}
	unlock := lockNpmResolution(pkgName, true)
	defer unlock()
	v, _ = getCacheItem(key)
	latest, ok = v.(*npm.PackageJSON)
	if !ok || !semverLessThan(latest.Version, version) {
		return
	}
	deleteCacheItem(key)
	npmResolutionEpoch(pkgName).Add(1)
	npmResolutions.Remove(DefaultNpmRC().resolutionKey(pkgName, "latest"))
	negativeCache.delete("404:"+DefaultNpmRC().getRegistryByPackageName(pkgName).Registry+pkgName+"@latest", false)
}

func (npmrc *NpmRC) getPackageInfoByDateContext(ctx context.Context, pkgName string, targetDate time.Time) (packageJson *npm.PackageJSON, err error) {
	reg := npmrc.getRegistryByPackageName(pkgName)
	targetTimeStr := targetDate.Format(time.DateOnly)
	cacheKey := reg.Registry + pkgName + "@date=" + targetTimeStr

	return npmrc.cachedResolution(ctx, pkgName, "date="+targetTimeStr, cacheKey, func(ctx context.Context) (*npm.PackageJSONRaw, error) {
		metadata, _, err := npmrc.fetchPackageMetadataContext(ctx, pkgName, "", false)
		if err != nil {
			return nil, err
		}

		resolvedVersion, err := npm.ResolveVersionByTime(metadata, targetDate)
		if err != nil {
			return nil, fmt.Errorf("date-based version resolution failed for %s@%s: %s", pkgName, targetTimeStr, err.Error())
		}

		raw, ok := metadata.Versions[resolvedVersion]
		if !ok {
			return nil, fmt.Errorf("resolved version %s of '%s' not found", resolvedVersion, pkgName)
		}
		raw.Name, raw.Version = pkgName, resolvedVersion

		return &raw, nil
	})
}

func (npmrc *NpmRC) installPackage(pkg npm.Package) (packageJson *npm.PackageJSON, err error) {
	return npmrc.installPackageContext(context.Background(), pkg)
}

// validatePackage rejects a package that leaves its own directory in the store or the storage.
func validatePackage(pkg npm.Package) error {
	pkgId := pkg.String()
	validName := pkg.Github || pkg.PkgPrNew || npm.ValidatePackageName(pkg.Name)
	if !validName || strings.ContainsRune(pkg.Version, '/') || !filepath.IsLocal(pkgId) || strings.ContainsAny(pkgId, "\\\x00") {
		return errors.New("invalid package path")
	}
	for segment := range strings.SplitSeq(pkgId, "/") {
		if segment == "." || segment == ".." {
			return errors.New("invalid package path")
		}
	}
	return nil
}

func lockInstall(ctx context.Context, key string) (func(), error) {
	done := make(chan struct{})
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		active, loaded := installLocks.LoadOrStore(key, done)
		if !loaded {
			return func() {
				installLocks.Delete(key)
				close(done)
			}, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-active.(chan struct{}):
		}
	}
}

func (npmrc *NpmRC) installPackageContext(ctx context.Context, pkg npm.Package) (packageJson *npm.PackageJSON, err error) {
	packageJson, err = npmrc.installPackageOnce(ctx, pkg)
	// the idle purge keeps the packages held by running builds
	if errors.Is(err, syscall.ENOSPC) && ctx.Err() == nil && npmStore != nil {
		npmStore.purgeIdle()
		packageJson, err = npmrc.installPackageOnce(ctx, pkg)
	}
	// the store path names a npm package, not its package.json
	if err == nil && !pkg.Github && !pkg.PkgPrNew && npm.IsExactVersion(pkg.Version) {
		packageJson.Name, packageJson.Version = pkg.Name, pkg.Version
	}
	return
}

func (npmrc *NpmRC) installPackageOnce(ctx context.Context, pkg npm.Package) (packageJson *npm.PackageJSON, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validatePackage(pkg); err != nil {
		return nil, err
	}
	defer useNpmPackage(ctx, pkg.String())()
	finalDir := filepath.Join(npmrc.StoreDir(), pkg.String())
	packageJsonPath := filepath.Join(finalDir, "node_modules", pkg.Name, "package.json")

	// check if the package has been installed
	var raw npm.PackageJSONRaw
	if utils.ParseJSONFile(packageJsonPath, &raw) == nil {
		packageJson = raw.ToNpmPackage()
		return
	}
	if message := npmrc.getCachedPackageNotFound(pkg); message != "" {
		return nil, errors.New(message)
	}

	// only one installation process is allowed at the same time for the same package
	unlock, err := lockInstall(ctx, pkg.String())
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// skip installation if the package has been installed by another request
	if utils.ParseJSONFile(packageJsonPath, &raw) == nil {
		packageJson = raw.ToNpmPackage()
		return
	}
	missingKey := "404:"
	if !pkg.Github && !pkg.PkgPrNew {
		missingKey += npmrc.getRegistryByPackageName(pkg.Name).Registry
	}
	missingKey += pkg.String() + "/install"
	if message := negativeCache.get(missingKey); message != "" {
		return nil, errors.New(message)
	}
	epoch := npmResolutionEpoch(pkg.Name).Load()
	defer func() {
		if err != nil && strings.HasSuffix(err.Error(), " not found") && (strings.HasPrefix(err.Error(), "tarball of package") || strings.HasPrefix(err.Error(), "github: repo")) {
			cacheRegistryMiss(pkg.Name, epoch, missingKey, err.Error())
		}
	}()
	if err = ensureDir(npmrc.StoreDir()); err != nil {
		return nil, err
	}
	installDir, err := os.MkdirTemp(npmrc.StoreDir(), ".install-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(installDir)
	packageJsonPath = filepath.Join(installDir, "node_modules", pkg.Name, "package.json")

	if pkg.Github {
		err = ghInstallContext(ctx, installDir, pkg.Name, pkg.Version)
		// ensure 'package.json' file if not exists after installing from github
		if err == nil && !existsFile(packageJsonPath) {
			packageData := map[string]any{"name": pkg.Name, "version": pkg.Version}
			var denoJson *npm.PackageJSON
			if deonJsonPath := filepath.Join(installDir, "node_modules", pkg.Name, "deno.json"); existsFile(deonJsonPath) {
				var raw npm.PackageJSONRaw
				if utils.ParseJSONFile(deonJsonPath, &raw) == nil {
					denoJson = raw.ToNpmPackage()
				}
			} else if deonJsoncPath := filepath.Join(installDir, "node_modules", pkg.Name, "deno.jsonc"); existsFile(deonJsoncPath) {
				data, err := os.ReadFile(deonJsoncPath)
				if err == nil {
					var raw npm.PackageJSONRaw
					if json.Unmarshal(stripJSONC(data), &raw) == nil {
						denoJson = raw.ToNpmPackage()
					}
				}
			}
			if denoJson != nil {
				for field, object := range map[string]npm.JSONObject{"imports": denoJson.Imports, "exports": denoJson.Exports} {
					values := map[string]string{}
					for key, value := range object.Values() {
						if s, ok := value.(string); ok {
							values[key] = s
						}
					}
					if len(values) > 0 {
						packageData[field] = values
					}
				}
			}
			data, encodeErr := json.Marshal(packageData)
			if encodeErr != nil {
				return nil, encodeErr
			}
			err = os.WriteFile(packageJsonPath, data, 0644)
			if err != nil {
				return
			}
		}
	} else if pkg.PkgPrNew {
		err = fetchPackageTarballContext(ctx, &NpmRegistry{}, installDir, pkg.Name, "https://pkg.pr.new/"+pkg.Name+"@"+pkg.Version)
	} else {
		reg := npmrc.getRegistryByPackageName(pkg.Name)
		tooLargeKey := "npm-too-large:" + reg.Registry + pkg.Name + "@"
		if npm.IsExactVersion(pkg.Version) && negativeCache.get(tooLargeKey+pkg.Version) != "" {
			return nil, errPackageTooLarge
		}
		info, fetchErr := npmrc.getPackageInfoContext(ctx, pkg.Name, pkg.Version)
		if fetchErr != nil {
			return nil, fetchErr
		}
		if info.Deprecated != "" {
			os.WriteFile(filepath.Join(installDir, "deprecated.txt"), []byte(info.Deprecated), 0644)
		}
		tooLargeKey += info.Version
		if npm.IsExactVersion(info.Version) && negativeCache.get(tooLargeKey) != "" {
			return nil, errPackageTooLarge
		}
		err = fetchPackageTarballContext(ctx, reg, installDir, info.Name, info.Dist.Tarball)
		if errors.Is(err, errPackageTooLarge) && npm.IsExactVersion(info.Version) {
			negativeCache.put(tooLargeKey, errPackageTooLarge.Error(), 0)
		}
	}
	if err != nil {
		return
	}

	err = utils.ParseJSONFile(packageJsonPath, &raw)
	if err != nil {
		err = fmt.Errorf("failed to install %s: %v", pkg.String(), err)
		return
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if err = ensureDir(filepath.Dir(finalDir)); err != nil {
		return nil, err
	}
	if err = os.RemoveAll(finalDir); err != nil {
		return nil, err
	}
	if err = os.Rename(installDir, finalDir); err != nil {
		return nil, err
	}

	packageJson = raw.ToNpmPackage()
	return
}

func (npmrc *NpmRC) installDependencies(wd string, pkgJson *npm.PackageJSON, npmMode bool) error {
	return npmrc.installDependenciesContext(context.Background(), wd, pkgJson, npmMode, nil)
}

func (npmrc *NpmRC) installDependenciesContext(ctx context.Context, wd string, pkgJson *npm.PackageJSON, npmMode bool, overrides map[string]string) error {
	ctx, release := withNpmPackageScope(ctx)
	defer release()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	type link struct {
		depth  int
		target string
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	links := map[string]link{}
	walked := map[string]int{}
	// a dependency tree can be huge, cap the parallel registry requests and downloads
	sema := make(chan struct{}, 16)
	setErr := func(err error) {
		// a registry timeout is a real error, ignore an error only after the install is canceled
		if err == nil || ctx.Err() != nil {
			return
		}
		mu.Lock()
		if firstErr == nil {
			firstErr = err
			cancel()
		}
		mu.Unlock()
	}
	var walk func(parent *npm.PackageJSON, depth int)
	walk = func(parent *npm.PackageJSON, depth int) {
		dependencies := map[string]string{}
		maps.Copy(dependencies, parent.Dependencies)
		// install peer dependencies if `npmMode` is true
		if npmMode {
			maps.Copy(dependencies, parent.PeerDependencies)
		}
		for name, version := range dependencies {
			if override, ok := overrides[name]; ok {
				version = override
			}
			if ctx.Err() != nil {
				return
			}
			wg.Go(func() {
				// name is the symlink path below, not necessarily the resolved package.
				if !npm.ValidatePackageName(name) {
					return
				}
				pkg := npm.Package{Name: name, Version: version}
				p, err := npm.ResolveDependencyVersion(version)
				if err != nil || p.Url != "" {
					setErr(err)
					return
				}
				if p.Name != "" {
					pkg = p
				}
				if strings.HasPrefix(pkg.Name, "@types/") {
					// skip installing `@types/*` packages
					return
				}
				select {
				case sema <- struct{}{}:
					defer func() { <-sema }()
				case <-ctx.Done():
					return
				}
				if pkg.Github {
					if err := pinGhDependency(ctx, &pkg); err != nil {
						setErr(err)
						return
					}
				} else if !npm.IsExactVersion(pkg.Version) && !pkg.PkgPrNew {
					p, e := npmrc.getPackageInfoContext(ctx, pkg.Name, pkg.Version)
					if e != nil {
						setErr(e)
						return
					}
					pkg.Version = p.Version
				}
				installed, err := npmrc.installPackageContext(ctx, pkg)
				if err != nil {
					setErr(err)
					return
				}
				// the flat `node_modules/<name>` slot belongs to the shallowest dependency,
				// and a package found at a shallower depth must be walked again
				mu.Lock()
				if l, ok := links[name]; !ok || depth < l.depth {
					links[name] = link{depth, filepath.Join(npmrc.StoreDir(), pkg.String(), "node_modules", pkg.Name)}
				}
				d, ok := walked[pkg.String()]
				shallower := !ok || depth < d
				if shallower {
					walked[pkg.String()] = depth
				}
				mu.Unlock()
				if shallower && (len(installed.Dependencies) > 0 || (len(installed.PeerDependencies) > 0 && npmMode)) {
					walk(installed, depth+1)
				}
			})
		}
	}
	walk(pkgJson, 0)
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	// link the installed packages to the node_modules directory of current build context
	for name, l := range links {
		linkDir := filepath.Join(wd, "node_modules", name)
		fi, err := os.Lstat(linkDir)
		if err == nil {
			if fi.Mode()&os.ModeSymlink == 0 {
				continue
			}
			// a direct dependency replaces the deeper one linked by a previous install,
			// and a link to a removed (purged) store copy is always replaced
			if l.depth > 0 {
				if _, err := os.Stat(linkDir); err == nil {
					continue
				}
			}
			if target, _ := os.Readlink(linkDir); target == l.target {
				continue
			}
			tmp := linkDir + "." + rand.Text()
			if err := os.Symlink(l.target, tmp); err != nil {
				return err
			}
			if err := os.Rename(tmp, linkDir); err != nil {
				os.Remove(tmp)
				return err
			}
			continue
		}
		if !os.IsNotExist(err) {
			return err
		}
		if strings.ContainsRune(name, '/') {
			ensureDir(filepath.Dir(linkDir))
		}
		if err := os.Symlink(l.target, linkDir); err != nil && !os.IsExist(err) {
			return err
		}
	}
	return nil
}

// pinGhDependency resolves the tag or branch of a github dependency to a commit,
// a tag of an exact version is kept as-is.
func pinGhDependency(ctx context.Context, pkg *npm.Package) error {
	if isCommitish(pkg.Version) || npm.IsExactVersion(strings.TrimPrefix(pkg.Version, "v")) {
		return nil
	}
	ref, err := url.QueryUnescape(pkg.Version)
	if err != nil {
		return err
	}
	version, err := resolveGhPackageVersion(ctx, EsmPath{GhPrefix: true, PkgName: pkg.Name, PkgVersion: ref})
	if err != nil {
		return err
	}
	pkg.Version = version
	return nil
}

// If the package is deprecated, a depreacted.txt file will be created by the `intallPackage` function
func (npmrc *NpmRC) isDeprecated(pkgName string, pkgVersion string) (string, error) {
	installDir := filepath.Join(npmrc.StoreDir(), pkgName+"@"+pkgVersion)
	data, err := os.ReadFile(filepath.Join(installDir, "deprecated.txt"))
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	return string(data), nil
}

func (reg *NpmRegistry) isRateLimited() bool {
	return time.Now().UnixNano() < reg.rateLimitedUntil.Load()
}

func (reg *NpmRegistry) hitRateLimit() {
	reg.rateLimitedUntil.Store(time.Now().Add(30 * time.Second).UnixNano())
}

// check if the registry supports the version route
// example: https://registry.npmjs.org/react/19.0.0
func (reg *NpmRegistry) isSupportVersionRoute(ctx context.Context, header http.Header) bool {
	if strings.HasPrefix(reg.Registry, npmRegistry) {
		return true
	}

	if state := reg.versionRoute.Load(); state != versionRouteUnknown {
		return state == versionRouteAvailable
	}

	u, err := url.Parse(reg.Registry + "react/19.0.0")
	if err != nil {
		return false
	}

	res, err := newFetchClient("esmd/"+VERSION, 15).FetchWithContext(ctx, u, header)
	if err != nil {
		return false
	}

	defer res.Body.Close()
	if res.StatusCode == 200 {
		reg.versionRoute.Store(versionRouteAvailable)
		return true
	}
	if res.StatusCode != 408 && res.StatusCode != 429 && res.StatusCode < 500 {
		reg.versionRoute.Store(versionRouteUnavailable)
	}
	return false
}

func sameURLOrigin(a *url.URL, b *url.URL) bool {
	if !strings.EqualFold(a.Scheme, b.Scheme) || !strings.EqualFold(a.Hostname(), b.Hostname()) {
		return false
	}
	aPort, bPort := a.Port(), b.Port()
	if aPort == bPort {
		return true
	}
	if strings.EqualFold(a.Scheme, "http") {
		return aPort == "" && bPort == "80" || aPort == "80" && bPort == ""
	}
	return strings.EqualFold(a.Scheme, "https") && (aPort == "" && bPort == "443" || aPort == "443" && bPort == "")
}

func fetchPackageTarballContext(ctx context.Context, reg *NpmRegistry, installDir string, pkgName string, tarballUrlStr string) (err error) {
	tarballUrl, err := url.Parse(tarballUrlStr)
	if err != nil {
		return
	}
	registryUrls := make([]*url.URL, 0, 2)
	for _, urlStr := range [...]string{reg.Registry, reg.BackupRegistry} {
		if urlStr != "" {
			if u, parseErr := url.Parse(urlStr); parseErr == nil {
				registryUrls = append(registryUrls, u)
			}
		}
	}
	isTrustedOrigin := func(u *url.URL) bool {
		for _, registryUrl := range registryUrls {
			if sameURLOrigin(u, registryUrl) {
				return true
			}
		}
		return false
	}

	// keep the path below the registry root, registries may be mounted under different paths
	backupUrlStr := ""
	if reg.BackupRegistry != "" && strings.HasPrefix(tarballUrlStr, reg.Registry) {
		backupUrlStr = reg.BackupRegistry + tarballUrlStr[len(reg.Registry):]
	}
	useBackup := backupUrlStr != "" && reg.isRateLimited()
	if useBackup {
		if tarballUrl, err = url.Parse(backupUrlStr); err != nil {
			return
		}
	}

	header := http.Header{}
	if isTrustedOrigin(tarballUrl) {
		if reg.Token != "" {
			header.Set("Authorization", "Bearer "+reg.Token)
		} else if reg.User != "" && reg.Password != "" {
			header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(reg.User+":"+reg.Password)))
		}
	}

	// no client timeout: a large tarball streams for long, the transport bounds the header and ctx the body
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	fetchClient := newFetchClient("esmd/"+VERSION, 0)
	checkRedirect := fetchClient.CheckRedirect
	fetchClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if !isTrustedOrigin(req.URL) {
			req.Header.Del("Authorization")
		}
		return checkRedirect(req, via)
	}

	retryTimes := 0
RETRY:
	if err := ctx.Err(); err != nil {
		return err
	}
	res, err := fetchClient.FetchWithContext(ctx, tarballUrl, header)
	if err != nil {
		if retryTimes < 3 {
			retryTimes++
			if sleepErr := sleepWithContext(ctx, time.Duration(retryTimes)*100*time.Millisecond); sleepErr != nil {
				return sleepErr
			}
			goto RETRY
		}
		err = fmt.Errorf("failed to download tarball of package '%s': %v", pkgName, err)
		return
	}
	defer res.Body.Close()

	// a lagging backup mirror may miss a new tarball, so its 404 is not a "not found"
	if (res.StatusCode == 404 || res.StatusCode == 401) && !useBackup {
		err = fmt.Errorf("tarball of package '%s' not found", pkgName)
		return
	}

	if res.StatusCode == 429 && !useBackup && backupUrlStr != "" {
		if tarballUrl, err = url.Parse(backupUrlStr); err != nil {
			return
		}
		useBackup = true
		res.Body.Close()
		reg.hitRateLimit()
		goto RETRY
	}

	if res.StatusCode != 200 {
		err = fmt.Errorf("could not download tarball of package '%s': %s", pkgName, res.Status)
		return
	}

	if res.ContentLength > maxPackageTarballSize {
		err = errPackageTooLarge
	} else {
		err = extractPackageTarballContext(ctx, installDir, pkgName, res.Body)
	}
	if err != nil {
		err = fmt.Errorf("failed to extract tarball of package '%s': %w", pkgName, err)
		// clear installDir if failed to extract tarball
		os.RemoveAll(installDir)
	}
	return
}

func extractPackageTarballContext(ctx context.Context, installDir string, pkgName string, tarball io.Reader) (err error) {
	download := &io.LimitedReader{R: tarball, N: maxPackageTarballSize + 1}
	unziped, err := gzip.NewReader(&contextReader{ctx: ctx, reader: download})
	if err != nil {
		if download.N == 0 {
			return errPackageTooLarge
		}
		return
	}
	defer unziped.Close()
	unpacked := &io.LimitedReader{R: unziped, N: maxPackageTarballSize + 1}
	err = extractPackageTarContext(ctx, installDir, pkgName, unpacked)
	if err == nil {
		// Include the gzip trailer and any remaining archive data in the limit.
		_, err = io.Copy(io.Discard, &contextReader{ctx: ctx, reader: unpacked})
	}
	if download.N == 0 || unpacked.N == 0 {
		err = errPackageTooLarge
	}
	return
}

func extractPackageTarContext(ctx context.Context, installDir string, pkgName string, archive io.Reader) (err error) {
	// pkgName is joined into the extraction path below.
	if !filepath.IsLocal(pkgName) {
		return errors.New("invalid package name: " + pkgName)
	}

	// Confine every write to installDir, including when a symlink is already at
	// the destination. Lexical path checks alone cannot provide that guarantee.
	if err = ensureDir(installDir); err != nil {
		return
	}
	root, err := os.OpenRoot(installDir)
	if err != nil {
		return
	}
	defer root.Close()

	// extract tarball
	tr := tar.NewReader(&contextReader{ctx: ctx, reader: archive})
	for entries := 0; ; entries++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if entries == maxPackageEntries {
			return errPackageTooLarge
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		// ignore large files
		if h.Size > maxAssetFileSize {
			continue
		}
		// normalize the filename
		_, filename := utils.SplitByFirstByte(utils.NormalizePathname(h.Name)[1:], '/')
		if filename == "" {
			continue
		}
		savepath := filepath.Join("node_modules", pkgName, filename)
		extname := filepath.Ext(savepath)
		if !(extname != "" && (npm.AssetExts[extname[1:]] || slices.Contains(moduleExts, extname) || extname == ".map" || extname == ".css" || extname == ".svelte" || extname == ".vue")) && !isLicenseFile(filename) {
			// ignore unsupported formats
			continue
		}
		if err := root.MkdirAll(filepath.Dir(savepath), 0755); err != nil {
			return err
		}
		f, err := root.OpenFile(savepath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0644)
		if err != nil {
			return err
		}
		n, err := io.Copy(f, &contextReader{ctx: ctx, reader: tr})
		closeErr := f.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		if n != h.Size {
			return errors.New("extractPackageTarball: incomplete file: " + savepath)
		}
	}

	return nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.reader.Read(p)
	if err == nil {
		if ctxErr := r.ctx.Err(); ctxErr != nil {
			return n, ctxErr
		}
	}
	return n, err
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
