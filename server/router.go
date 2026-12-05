package server

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/esm-dev/esm.sh/internal/importmap"
	"github.com/esm-dev/esm.sh/internal/npm"
	"github.com/esm-dev/esm.sh/internal/storage"
	esbuild "github.com/ije/esbuild-internal/api"
	"github.com/ije/esbuild-internal/ast"
	"github.com/ije/esbuild-internal/cache"
	esbuild_config "github.com/ije/esbuild-internal/config"
	"github.com/ije/esbuild-internal/fs"
	esbuild_logger "github.com/ije/esbuild-internal/logger"
	"github.com/ije/esbuild-internal/resolver"
	"github.com/ije/esbuild-internal/xxhash"
	"github.com/ije/gox/log"
	"github.com/ije/gox/set"
	"github.com/ije/gox/utils"
	"github.com/ije/gox/valid"
)

type RouteKind uint8

const (
	// module entry
	EsmEntry RouteKind = iota
	// js/css build
	EsmBuild
	// source map
	EsmSourceMap
	// *.d.ts
	EsmDts
	// package raw file
	RawFile
)

const (
	ccMustRevalidate = "public, max-age=0, must-revalidate"
	ccTenMinutes     = "public, max-age=600, stale-if-error=86400"
	ccOneDay         = "public, max-age=86400, stale-if-error=86400"
	ccNpmQuery       = "public, max-age=%d, stale-while-revalidate=86400, stale-if-error=86400"
	ccImmutable      = "public, max-age=31536000, immutable"
	ctHTML           = "text/html; charset=utf-8"
	ctCSS            = "text/css; charset=utf-8"
	ctJSON           = "application/json; charset=utf-8"
	ctJavaScript     = "application/javascript; charset=utf-8"
	ctTypeScript     = "application/typescript; charset=utf-8"
)

func esmRouter(esmStorage storage.Storage, logger *log.Logger) http.Handler {
	var (
		startTime  = time.Now()
		globalETag = fmt.Sprintf(`W/"%s"`, VERSION)
		buildQueue = NewBuildQueue(int(config.BuildConcurrency), time.Duration(config.BuildTimeout)*time.Second)
		npmrc      = DefaultNpmRC()
		metaDB     = NewBuildMetaDB(esmStorage)
	)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pathname := r.URL.Path
		header := w.Header()

		// ban malicious requests
		hasDotPath := strings.Contains(pathname, "/.")
		if hasDotPath {
			hasDotPath = strings.Contains(strings.ReplaceAll(pathname, "/node_modules/.pnpm/", "/node_modules/"), "/.")
		}
		if strings.HasSuffix(pathname, ".env") || strings.HasSuffix(pathname, ".php") || hasDotPath {
			header.Set("Cache-Control", ccImmutable)
			writeStatus(w, 404, "not found")
			return
		}

		// handle POST API requests
		switch r.Method {
		case "HEAD", "GET":
			// continue
		case "POST":
			switch pathname {
			case "/transform":
				var options TransformOptions
				err := json.NewDecoder(io.LimitReader(r.Body, 2*MB)).Decode(&options)
				r.Body.Close()
				if err != nil {
					writeJSONError(w, 400, "require valid json body")
					return
				}
				if options.Code == "" {
					writeJSONError(w, 400, "Code is required")
					return
				}
				if len(options.Code) > MB {
					writeJSONError(w, 413, "Code is too large")
					return
				}
				if targets[options.Target] == 0 {
					options.Target = "esnext"
				}
				if options.Lang == "" && options.Filename != "" {
					_, options.Lang = utils.SplitByLastByte(options.Filename, '.')
				}

				h := sha1.New()
				for _, field := range []string{options.Lang, options.Code, options.Target, string(options.ImportMapRaw), options.JSXImportSource, options.SourceMap, strconv.FormatBool(options.Minify), options.Filename} {
					fmt.Fprintf(h, "%d:", len(field))
					io.WriteString(h, field)
				}
				hash := hex.EncodeToString(h.Sum(nil))
				savePath := normalizeSavePath(fmt.Sprintf("modules/transform/%s.mjs", hash))

				// if previous build exists, return it directly
				if file, _, err := esmStorage.Get(savePath); err == nil {
					data, err := io.ReadAll(file)
					file.Close()
					if err != nil {
						writeJSONError(w, 500, "failed to read code")
						return
					}
					output := TransformOutput{
						Code: string(data),
					}
					file, _, err = esmStorage.Get(savePath + ".map")
					if err == nil {
						data, err = io.ReadAll(file)
						file.Close()
						if err == nil {
							output.Map = string(data)
						}
					}
					writeJSON(w, 200, output)
					return
				}

				var importMap *importmap.ImportMap
				if len(options.ImportMapRaw) > 0 {
					importMap, err = importmap.Parse(nil, options.ImportMapRaw)
					if err != nil {
						writeJSONError(w, 400, "Invalid ImportMap")
						return
					}
				}

				output, err := transform(&ResolvedTransformOptions{
					TransformOptions: options,
					importMap:        importMap,
				})
				if err != nil {
					writeJSONError(w, 400, err.Error())
					return
				}
				if len(output.Map) > 0 {
					output.Code = fmt.Sprintf("%s//# sourceMappingURL=+%s", output.Code, path.Base(savePath)+".map")
					err = esmStorage.Put(savePath+".map", strings.NewReader(output.Map))
					if err != nil {
						logger.Errorf("storage.put(%s): %v", savePath+".map", err)
						writeJSONError(w, 500, "failed to store source map")
						return
					}
				}
				err = esmStorage.Put(savePath, strings.NewReader(output.Code))
				if err != nil {
					logger.Errorf("storage.put(%s): %v", savePath, err)
					writeJSONError(w, 500, "failed to store transformed code")
					return
				}
				header.Set("Cache-Control", ccMustRevalidate)
				writeJSON(w, 200, output)
				return

			case "/purge":
				if !config.PurgeAPI.Enable {
					writeStatus(w, 403, "cache purge is disabled")
					return
				}
				// optional GitHub OAuth gate, stacked on top of the proof-of-work
				limiterKey := "ip:" + remoteIP(r)
				if githubOAuthEnabled() {
					session := githubSessionFromRequest(r)
					if session == nil {
						writeJSON(w, 401, map[string]any{"code": 401, "message": "GitHub login required", "login": "/purge/login"})
						return
					}
					limiterKey = "user:" + session.Login
				}
				var req purgeRequest
				err := json.NewDecoder(io.LimitReader(r.Body, MB)).Decode(&req)
				r.Body.Close()
				if err != nil {
					writeJSONError(w, 400, "require valid json body")
					return
				}
				limited := false
				if !powVerify("purge", req.Challenge, req.Nonce, func() bool {
					// count the quota after the proof-of-work, cheap invalid requests must not use up a shared IP's quota
					limited = !purgeRateAllowed(limiterKey)
					return !limited
				}) {
					if limited {
						writeJSONError(w, 429, "too many purge requests, please try again later")
					} else {
						writeJSONError(w, 400, "invalid or expired proof-of-work challenge")
					}
					return
				}
				pathname, err := parsePurgeInput(req.URL)
				if err != nil {
					writeJSONError(w, 400, err.Error())
					return
				}
				esmPath, _, _, _, _, err := parseEsmPathSyntax(pathname)
				if err != nil {
					writeJSONError(w, 400, err.Error())
					return
				}
				cacheKeys := deleteCacheItemsWithPrefix("404:" + esmPath.PkgName + "@")
				keys, err := negativeCache.delete("404:"+npmrc.getRegistryByPackageName(esmPath.PkgName).Registry+esmPath.PkgName+"@", true)
				if err != nil {
					writeJSONError(w, 500, "failed to purge cache: "+err.Error())
					return
				}
				cacheKeys = append(cacheKeys, keys...)
				esmPath, _, exactVersion, _, _, err := parseEsmPathContext(r.Context(), npmrc, pathname)
				if err != nil {
					if writePathResolutionError(w, r, err, true) {
						return
					}
					writeJSONError(w, 400, err.Error())
					return
				}
				resp, err := purgePackageCache(npmrc, metaDB, esmStorage, logger, esmPath, exactVersion, getOrigin(r), pathname)
				if err != nil {
					writeJSONError(w, 500, "failed to purge cache: "+err.Error())
					return
				}
				resp.CacheKeys = append(resp.CacheKeys, cacheKeys...)
				header.Set("Cache-Control", ccMustRevalidate)
				writeJSON(w, 200, resp)
				return

			default:
				writeStatus(w, 404, "not found")
				return
			}
		default:
			writeStatus(w, 405, "Method Not Allowed")
			return
		}

		if endsWith(pathname, ".d.ts", ".d.mts", ".d.cts") && strings.Contains(pathname, "//") {
			canonical := *r.URL
			canonical.Path = path.Clean(pathname)
			canonical.RawPath = path.Clean(r.URL.EscapedPath())
			redirect(w, canonical.RequestURI(), true)
			return
		}

		// strip trailing slash
		if pl := len(pathname); pl > 1 && pathname[pl-1] == '/' {
			pathname = pathname[:pl-1]
		}

		// strip loc suffix
		// e.g. https://esm.sh/react@19.0.0/es2022/react.mjs:2:3
		{
			p, loc := utils.SplitByLastByte(pathname, ':')
			if loc != "" && valid.IsDigtalOnlyString(loc) {
				p2, loc2 := utils.SplitByLastByte(p, ':')
				if loc2 != "" && valid.IsDigtalOnlyString(loc2) {
					pathname = p2
				} else {
					pathname = p
				}
			}
		}

		// static routes
		switch pathname {
		case "/favicon.ico":
			favicon, err := embedFS.ReadFile("embed/favicon.ico")
			if err != nil {
				writeStatus(w, 500, err.Error())
				return
			}
			header.Set("Content-Type", "image/x-icon")
			header.Set("Cache-Control", ccImmutable)
			writeBody(w, favicon)
			return

		case "/robots.txt":
			header.Set("Content-Type", "text/plain; charset=utf-8")
			writeBody(w, []byte("User-agent: *\nAllow: /\n"))
			return

		case "/":
			appendVaryHeader(header, "User-Agent")
			if strings.HasPrefix(r.UserAgent(), "Deno/") {
				header.Set("Content-Type", ctJavaScript)
				writeBody(w, []byte(`throw new Error("[esm.sh] The deno CLI has been deprecated, please use our vscode extension instead: https://marketplace.visualstudio.com/items?itemName=ije.esm-vscode")`))
				return
			}
			if r.Header.Get("If-None-Match") == globalETag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			cacheTtl := 31536000
			if DEBUG {
				cacheTtl = 0
			}
			indexHTML, err := withCache("index.html", time.Duration(cacheTtl)*time.Second, func() (indexHTML []byte, _ string, err error) {
				readme, err := os.ReadFile("README.md")
				if err != nil {
					fetchClient := newFetchClient(r.UserAgent(), 15)
					readmeUrl, _ := url.Parse("https://raw.githubusercontent.com/esm-dev/esm.sh/refs/heads/main/README.md")
					var res *http.Response
					res, err = fetchClient.Fetch(readmeUrl, nil)
					if err != nil {
						err = errors.New("failed to fetch README.md from GitHub")
						return
					}
					defer res.Body.Close()
					if res.StatusCode != 200 {
						err = errors.New("failed to fetch README.md from GitHub: " + res.Status)
						return
					}
					readme, err = io.ReadAll(res.Body)
				}
				if err != nil {
					err = errors.New("failed to read readme: " + err.Error())
					return
				}
				readme = bytes.ReplaceAll(readme, []byte("./server/embed/"), []byte("/embed/"))
				readme = bytes.ReplaceAll(readme, []byte("./HOSTING.md"), []byte("https://github.com/esm-dev/esm.sh/blob/main/HOSTING.md"))
				indexHTML, err = embedFS.ReadFile("embed/index.html")
				if err != nil {
					err = errors.New("failed to read index.html: " + err.Error())
					return
				}
				readmeStrLit, err := json.Marshal(string(readme))
				if err != nil {
					err = errors.New("failed to marshal README: " + err.Error())
					return
				}
				indexHTML = bytes.ReplaceAll(indexHTML, []byte("README"), readmeStrLit)
				return
			})
			if err != nil {
				writeStatus(w, 500, err.Error())
				return
			}
			// the cached page is shared by all hosts, so the origin is applied per request
			if origin := getOrigin(r); origin != "https://esm.sh" {
				indexHTML = bytes.ReplaceAll(indexHTML, []byte("https://esm.sh"), []byte(origin))
			}
			header.Set("Content-Type", ctHTML)
			header.Set("Cache-Control", ccMustRevalidate)
			header.Set("Etag", globalETag)
			writeBody(w, indexHTML)
			return

		case "/status.json":
			diskStatus := "ok"
			switch checkDiskStatus() {
			case DiskStatusFull:
				diskStatus = "full"
			case DiskStatusLow:
				diskStatus = "low"
			case DiskStatusError:
				diskStatus = "error"
			}

			header.Set("Cache-Control", ccMustRevalidate)
			writeJSON(w, 200, map[string]any{
				"buildQueue": buildQueue.Snapshot(),
				"version":    VERSION,
				"uptime":     time.Since(startTime).String(),
				"disk":       diskStatus,
			})
			return

		case "/error.js":
			switch query := r.URL.Query(); query.Get("type") {
			case "resolve":
				errorJS(w, fmt.Sprintf(
					`Could not resolve "%s" (Imported by "%s")`,
					query.Get("name"),
					query.Get("importer"),
				))
			case "unsupported-node-builtin-module":
				errorJS(w, fmt.Sprintf(
					`Unsupported Node builtin module "%s" (Imported by "%s")`,
					query.Get("name"),
					query.Get("importer"),
				))
			case "unsupported-node-native-module":
				errorJS(w, fmt.Sprintf(
					`Unsupported node native module "%s" (Imported by "%s")`,
					query.Get("name"),
					query.Get("importer"),
				))
			case "unsupported-npm-package":
				errorJS(w, fmt.Sprintf(
					`Unsupported NPM package "%s" (Imported by "%s")`,
					query.Get("name"),
					query.Get("importer"),
				))
			case "unsupported-file-dependency":
				errorJS(w, fmt.Sprintf(
					`Unsupported file dependency "%s" (Imported by "%s")`,
					query.Get("name"),
					query.Get("importer"),
				))
			case "unsupported-git-dependency":
				errorJS(w, fmt.Sprintf(
					`Unsupported git dependency "%s" (Imported by "%s")`,
					query.Get("name"),
					query.Get("importer"),
				))
			case "invalid-jsr-dependency":
				errorJS(w, fmt.Sprintf(
					`Invalid jsr dependency "%s" (Imported by "%s")`,
					query.Get("name"),
					query.Get("importer"),
				))
			case "invalid-http-dependency":
				errorJS(w, fmt.Sprintf(
					`Invalid http dependency "%s" (Imported by "%s")`,
					query.Get("name"),
					query.Get("importer"),
				))
			default:
				header.Set("Cache-Control", ccOneDay)
				writeStatus(w, 500, "Unknown error")
			}
			return

		// builtin scripts
		case "/tsx", "/run":
			ifNoneMatch := r.Header.Get("If-None-Match")
			if ifNoneMatch == globalETag && !DEBUG {
				w.WriteHeader(http.StatusNotModified)
				return
			}

			// determine build target by `?target` query or `User-Agent` header
			target := strings.ToLower(r.URL.Query().Get("target"))
			targetFromUA := targets[target] == 0
			if targetFromUA {
				target = getBuildTargetByUA(r.UserAgent())
			}

			cacheTtl := 31536000
			if DEBUG {
				cacheTtl = 0
			}
			filename := "embed/" + pathname[1:] + ".ts"
			if pathname == "/run" {
				filename = "embed/tsx.ts"
			}
			js, err := withCache(filename+"?"+target, time.Duration(cacheTtl)*time.Second, func() (js []byte, _ string, err error) {
				data, err := embedFS.ReadFile(filename)
				if err != nil {
					return
				}
				// replace `$TARGET` with the target
				data = bytes.ReplaceAll(data, []byte("$TARGET"), []byte(target))
				js, err = minify(string(data), esbuild.LoaderTS, targets[target])
				return
			})
			if err != nil {
				writeStatus(w, 500, err.Error())
				return
			}
			if DEBUG {
				header.Set("Cache-Control", ccMustRevalidate)
			} else {
				header.Set("Cache-Control", ccOneDay)
			}
			header.Set("Etag", globalETag)
			if targetFromUA {
				appendVaryHeader(header, "User-Agent")
			}
			header.Set("Content-Type", ctJavaScript)
			writeBody(w, js)
			return

		case "/install":
			data, err := embedFS.ReadFile("embed/install.sh")
			if err != nil {
				header.Set("Cache-Control", ccImmutable)
				writeStatus(w, 404, "not found")
				return
			}
			header.Set("Content-Type", "text/plain; charset=utf-8")
			header.Set("Cache-Control", ccMustRevalidate)
			writeBody(w, data)
			return

		case "/purge":
			data, err := embedFS.ReadFile("embed/purge.html")
			if err != nil {
				header.Set("Cache-Control", ccImmutable)
				writeStatus(w, 404, "not found")
				return
			}
			header.Set("Content-Type", ctHTML)
			header.Set("Cache-Control", ccMustRevalidate)
			writeBody(w, data)
			return

		case "/pow/challenge":
			challenge, err := newPowChallenge(r.URL.Query().Get("scope"))
			if err != nil {
				if errors.Is(err, errUnknownPowScope) {
					writeStatus(w, 400, err.Error())
				} else {
					writeStatus(w, 500, err.Error())
				}
				return
			}
			header.Set("Cache-Control", "no-store")
			writeJSON(w, 200, challenge)
			return

		case "/purge/auth.json":
			login := ""
			if session := githubSessionFromRequest(r); session != nil {
				login = session.Login
			}
			header.Set("Cache-Control", "no-store")
			writeJSON(w, 200, map[string]any{"github": githubOAuthEnabled(), "login": login})
			return

		case "/login", "/purge/login":
			githubOAuthLogin(w, r)
			return

		case "/purge/callback":
			githubOAuthCallback(w, r, logger)
			return

		case "/purge/logout":
			purgeOAuthLogout(w, r)
			return
		}

		// module generated by the `/transform` API
		if strings.HasPrefix(pathname, "/+") {
			hash, ext := utils.SplitByFirstByte(pathname[2:], '.')
			if len(hash) != 40 || !valid.IsHexString(hash) {
				header.Set("Cache-Control", ccImmutable)
				writeStatus(w, 404, "Not Found")
				return
			}
			savePath := normalizeSavePath(fmt.Sprintf("modules/transform/%s.%s", hash, ext))
			f, fi, err := esmStorage.Get(savePath)
			if err != nil {
				if err == storage.ErrNotFound {
					writeStatus(w, 404, "Not Found")
					return
				}
				logger.Errorf("storage.get(%s): %v", savePath, err)
				writeStatus(w, 500, "Storage error, please try again")
				return
			}
			if strings.HasSuffix(pathname, ".map") {
				header.Set("Content-Type", ctJSON)
			} else {
				header.Set("Content-Type", ctJavaScript)
			}
			header.Set("Content-Length", fmt.Sprintf("%d", fi.Size()))
			header.Set("Last-Modified", fi.ModTime().UTC().Format(http.TimeFormat))
			header.Set("Cache-Control", ccImmutable)
			writeReader(w, f)
			return
		}

		// node libs
		if strings.HasPrefix(pathname, "/node/") {
			if !strings.HasSuffix(pathname, ".mjs") {
				header.Set("Cache-Control", ccImmutable)
				writeStatus(w, 404, "Not Found")
				return
			}
			name := pathname[6:]
			js, ok := getNodeRuntimeJS(name)
			if !ok {
				if !nodeBuiltinModules[strings.TrimSuffix(name, ".mjs")] {
					header.Set("Cache-Control", ccImmutable)
					writeStatus(w, 404, "Not Found")
					return
				}
				js = []byte("export default {}")
			}
			if strings.HasPrefix(name, "chunk-") {
				header.Set("Cache-Control", ccImmutable)
			} else {
				ifNoneMatch := r.Header.Get("If-None-Match")
				if ifNoneMatch == globalETag && !DEBUG {
					w.WriteHeader(http.StatusNotModified)
					return
				}
				header.Set("Cache-Control", ccOneDay)
				header.Set("Etag", globalETag)
			}
			header.Set("Content-Type", ctJavaScript)
			writeBody(w, js)
			return
		}

		// embed assets
		if strings.HasPrefix(pathname, "/embed/") {
			data, err := embedFS.ReadFile(pathname[1:])
			if err != nil {
				header.Set("Cache-Control", ccImmutable)
				writeStatus(w, 404, "not found")
				return
			}
			if DEBUG {
				header.Set("Cache-Control", ccMustRevalidate)
			} else {
				if r.Header.Get("If-None-Match") == globalETag {
					w.WriteHeader(http.StatusNotModified)
					return
				}
				header.Set("Etag", globalETag)
				header.Set("Cache-Control", ccOneDay)
			}
			contentType := getContentType(pathname)
			if contentType != "" {
				header.Set("Content-Type", contentType)
			}
			writeBody(w, data)
			return
		}

		// check `/*pathname` pattern
		asteriskPrefix := false
		if strings.HasPrefix(pathname, "/*") {
			asteriskPrefix = true
			pathname = "/" + pathname[2:]
		} else if strings.HasPrefix(pathname, "/gh/*") {
			asteriskPrefix = true
			pathname = "/gh/" + pathname[5:]
		} else if strings.HasPrefix(pathname, "/github.com/*") {
			asteriskPrefix = true
			pathname = "/gh/" + pathname[13:]
		} else if strings.HasPrefix(pathname, "/pr/*") {
			asteriskPrefix = true
			pathname = "/pr/" + pathname[5:]
		} else if strings.HasPrefix(pathname, "/pkg.pr.new/*") {
			asteriskPrefix = true
			pathname = "/pr/" + pathname[13:]
		}

		esmPath, extraQuery, isExactVersion, target, xArgs, err := parseEsmPathContext(r.Context(), npmrc, pathname)
		if err != nil {
			if writePathResolutionError(w, r, err, false) {
				return
			}
			status := 500
			message := err.Error()
			if strings.HasPrefix(message, "invalid") {
				status = 400
				header.Set("Cache-Control", ccImmutable)
			} else if strings.HasSuffix(message, " not found") {
				status = 404
				header.Set("Cache-Control", ccTenMinutes)
			}
			writeStatus(w, status, message)
			return
		}

		if !config.AllowList.IsEmpty() && !config.AllowList.IsPackageAllowed(esmPath.PackageId()) {
			header.Set("Cache-Control", "public, max-age=3600")
			writeStatus(w, 403, "forbidden")
			return
		}

		if !config.BanList.IsEmpty() && config.BanList.IsPackageBanned(esmPath.PackageId()) {
			header.Set("Cache-Control", "public, max-age=3600")
			writeStatus(w, 403, "forbidden")
			return
		}
		if message := npmrc.getCachedPackageNotFound(esmPath.Package()); message != "" {
			header.Set("Cache-Control", ccTenMinutes)
			writeStatus(w, 404, message)
			return
		}

		origin := getOrigin(r)

		registryPrefix := ""
		if esmPath.GhPrefix {
			registryPrefix = "/gh"
		} else if esmPath.PrPrefix {
			registryPrefix = "/pr"
		}

		// redirect `/@types/PKG` to it's main dts file
		if strings.HasPrefix(esmPath.PkgName, "@types/") && esmPath.SubPath == "" {
			info, err := npmrc.getPackageInfo(esmPath.PkgName, esmPath.PkgVersion)
			if err != nil {
				writePackageError(w, err)
				return
			}
			types := "index.d.ts"
			if info.Types != "" {
				types = info.Types
			} else if info.Main != "" && endsWith(info.Main, ".d.ts", ".d.mts", ".d.cts") {
				types = info.Main
			}
			if strings.HasSuffix(types, ".d") {
				types += ".ts"
			} else if !endsWith(types, ".d.ts", ".d.mts", ".d.cts") {
				types += ".d.ts"
			}
			redirect(w, fmt.Sprintf("%s/%s@%s%s", origin, info.Name, info.Version, utils.NormalizePathname(types)), isExactVersion)
			return
		}

		// redirect to the main css path for CSS packages
		if css := cssPackages[esmPath.PkgName]; css != "" && esmPath.SubPath == "" {
			url := fmt.Sprintf("%s/%s/%s", origin, esmPath.PackageId(), css)
			redirect(w, url, isExactVersion)
			return
		}

		rawPathname := pathname
		rawQuery := r.URL.RawQuery

		// support `https://esm.sh/react?dev&target=es2020/jsx-runtime` pattern for jsx transformer
		for _, jsxRuntime := range []string{"/jsx-runtime", "/jsx-dev-runtime"} {
			if strings.HasSuffix(rawQuery, jsxRuntime) {
				if esmPath.SubPath == "" {
					esmPath.SubPath = jsxRuntime[1:]
				} else {
					esmPath.SubPath = esmPath.SubPath + jsxRuntime
				}
				pathname = fmt.Sprintf("/%s/%s", esmPath.PkgName, esmPath.SubPath)
				rawQuery = strings.TrimSuffix(rawQuery, jsxRuntime)
				r.URL.RawQuery = rawQuery
				break
			}
		}

		// apply the extra query if exists
		if extraQuery != "" {
			qs := []string{extraQuery}
			if rawQuery != "" {
				qs = append(qs, rawQuery)
			}
			r.URL.RawQuery = strings.Join(qs, "&")
		}

		// parse the query
		// todo: validate query
		query := r.URL.Query()
		// `?no-dts` only drops the `X-TypeScript-Types` header, it never changes the module
		noDts := query.Has("no-dts") || query.Has("no-check")

		// use `?path=$PATH` query to override the pathname
		if v := query.Get("path"); v != "" {
			esmPath.SubPath = utils.NormalizePathname(v)[1:]
		}

		// check the path kind
		pathKind := EsmEntry
		hasTargetSegment := target != ""
		if esmPath.SubPath != "" {
			ext := path.Ext(pathname)
			switch ext {
			case ".mjs":
				if hasTargetSegment {
					pathKind = EsmBuild
				}
			case ".ts", ".mts", ".cts", ".tsx":
				if strings.HasSuffix(pathname, ".d"+ext) || query.Has("dts") {
					pathKind = EsmDts
				}
			case ".css":
				if hasTargetSegment {
					pathKind = EsmBuild
				} else {
					pathKind = RawFile
				}
			case ".map":
				if hasTargetSegment {
					pathKind = EsmSourceMap
				} else {
					pathKind = RawFile
				}
			default:
				if (ext != "" && npm.AssetExts[ext[1:]]) || isLicenseFile(pathname) {
					pathKind = RawFile
				}
			}
		}

		rawFlag := query.Has("raw") || strings.HasPrefix(r.Host, "raw.")
		if rawFlag {
			pathKind = RawFile
		}

		// restore the original path extension
		if pathKind == RawFile && esmPath.SubPath != "" {
			extname := path.Ext(pathname)
			if !strings.HasSuffix(esmPath.SubPath, extname) {
				esmPath.SubPath += extname
			}
		}

		rawNotFoundKey := ""
		if isExactVersion && pathKind == RawFile {
			mode := ""
			if query.Has("module") {
				mode = "module"
			}
			if hasTargetSegment && !rawFlag {
				mode += ":relative:" + target
			}
			rawNotFoundKey = "404-path:" + esmPath.PackageId() + "/raw:" + esmPath.SubPath + "?" + mode
			if message := negativeCache.get(rawNotFoundKey); message != "" {
				header.Set("Cache-Control", ccImmutable)
				writeStatus(w, 404, message)
				return
			}
		}
		writeRawNotFound := func(message string) {
			if rawNotFoundKey != "" {
				negativeCache.put(rawNotFoundKey, message, 0)
			}
			header.Set("Cache-Control", ccImmutable)
			writeStatus(w, 404, message)
		}

		if pathKind == RawFile && !esmPath.GhPrefix && !rawFlag && esmPath.SubPath != "" && strings.HasSuffix(esmPath.SubPath, ".map") {
			pkgJson, err := npmrc.installPackage(esmPath.Package())
			if err != nil {
				writePackageError(w, err)
				return
			}
			filename := path.Join(npmrc.StoreDir(), esmPath.PackageId(), "node_modules", esmPath.PkgName, esmPath.SubPath)
			stat, err := os.Lstat(filename)
			if err != nil {
				if os.IsNotExist(err) {
					if _, ok := pkgJson.Exports.Get("./" + esmPath.SubPath); ok {
						pathKind = EsmEntry
					}
				} else {
					writeStatus(w, 500, err.Error())
					return
				}
			} else if stat.IsDir() {
				if _, ok := pkgJson.Exports.Get("./" + esmPath.SubPath); ok {
					pathKind = EsmEntry
				}
			}
		}

		// redirect to the url with exact package version
		if !isExactVersion {
			if hasTargetSegment {
				pkgName := esmPath.PackageId()
				pkgEnd := 1 + strings.Count(esmPath.PkgName, "/")
				if esmPath.GhPrefix || esmPath.PrPrefix || strings.HasPrefix(rawPathname, "/jsr/") || strings.HasPrefix(rawPathname, "/jsr.io/") {
					pkgEnd++
				}
				subPath := "/" + strings.SplitN(rawPathname, "/", pkgEnd+2)[pkgEnd+1]
				if strings.HasPrefix(pkgName, "@jsr/") {
					pkgName = "jsr/@" + strings.ReplaceAll(pkgName[5:], "__", "/")
				}
				if asteriskPrefix {
					if esmPath.GhPrefix || esmPath.PrPrefix {
						pkgName = pkgName[0:3] + "*" + pkgName[3:]
					} else {
						pkgName = "*" + pkgName
					}
				}
				if extraQuery != "" {
					pkgName += "&" + extraQuery
				}
				redirectPath := &url.URL{Path: subPath, RawQuery: rawQuery}
				redirect(w, origin+"/"+pkgName+redirectPath.String(), false)
				return
			}
			if pathKind != EsmEntry {
				pkgName := esmPath.PkgName
				pkgVersion := esmPath.PkgVersion
				subPath := ""
				query := ""
				if strings.HasPrefix(pkgName, "@jsr/") {
					pkgName = "jsr/@" + strings.ReplaceAll(pkgName[5:], "__", "/")
				}
				if asteriskPrefix {
					pkgName = "*" + pkgName
				}
				if esmPath.SubPath != "" {
					subPath = "/" + esmPath.SubPath
					// workaround for es5-ext "../#/.." path
					if esmPath.PkgName == "es5-ext" {
						subPath = strings.ReplaceAll(subPath, "/#/", "/%23/")
					}
				}
				if extraQuery != "" {
					pkgVersion += "&" + extraQuery
				}
				if rawQuery != "" {
					query = "?" + rawQuery
				}
				redirect(w, fmt.Sprintf("%s%s/%s@%s%s%s", origin, registryPrefix, pkgName, pkgVersion, subPath, query), false)
				return
			}
		}

		if esmPath.GhPrefix && hasTargetSegment && pathKind == RawFile && !rawFlag && esmPath.SubPath != "" {
			assetURL := &url.URL{Path: "/" + esmPath.String(), RawQuery: r.URL.RawQuery}
			redirect(w, origin+assetURL.String(), true)
			return
		}

		// Fetch GitHub assets directly without installing the repository.
		if esmPath.GhPrefix && pathKind == RawFile && esmPath.SubPath != "" && !(query.Has("module") && endsWith(esmPath.SubPath, ".css", ".json", ".wasm")) {
			rawURL := &url.URL{
				Scheme: "https",
				Host:   "raw.githubusercontent.com",
				Path:   "/" + esmPath.PkgName + "/" + esmPath.PkgVersion + "/" + esmPath.SubPath,
			}
			requestHeader := http.Header{}
			if etag := r.Header.Get("If-None-Match"); etag != "" {
				requestHeader.Set("If-None-Match", etag)
			}
			client := newFetchClient("esmd/"+VERSION, 30)
			res, err := client.FetchWithContext(r.Context(), rawURL, requestHeader)
			if err != nil {
				writeStatus(w, 502, err.Error())
				return
			}
			defer res.Body.Close()
			if res.StatusCode != 200 && res.StatusCode != 304 {
				if res.StatusCode == 404 {
					writeRawNotFound(http.StatusText(res.StatusCode))
					return
				}
				writeStatus(w, res.StatusCode, http.StatusText(res.StatusCode))
				return
			}
			if res.ContentLength > maxAssetFileSize {
				header.Set("Cache-Control", ccImmutable)
				writeStatus(w, 403, "File Too Large")
				return
			}
			// the size is unknown for a compressed body, so buffer it to check the limit
			var data []byte
			if res.StatusCode == 200 && res.ContentLength < 0 && r.Method != http.MethodHead {
				data, err = io.ReadAll(io.LimitReader(res.Body, maxAssetFileSize+1))
				if err != nil {
					writeStatus(w, 502, err.Error())
					return
				}
				if len(data) > maxAssetFileSize {
					header.Set("Cache-Control", ccImmutable)
					writeStatus(w, 403, "File Too Large")
					return
				}
			}
			for _, key := range []string{"ETag", "Last-Modified"} {
				if value := res.Header.Get(key); value != "" {
					header.Set(key, value)
				}
			}
			header.Set("Cache-Control", ccImmutable)
			if res.StatusCode == 304 {
				w.WriteHeader(304)
				return
			}
			contentType := getContentType(esmPath.SubPath)
			if endsWith(esmPath.SubPath, ".ts", ".mts", ".cts", ".tsx") {
				contentType = ctTypeScript
			} else if contentType == "" {
				contentType = res.Header.Get("Content-Type")
			}
			setRawFileContentType(header, contentType)
			if res.ContentLength < 0 {
				if r.Method == http.MethodHead {
					w.WriteHeader(200)
					return
				}
				writeBody(w, data)
				return
			}
			header.Set("Content-Length", strconv.FormatInt(res.ContentLength, 10))
			if r.Method == http.MethodHead {
				w.WriteHeader(200)
				return
			}
			io.Copy(w, res.Body)
			return
		}

		// [warning] keep this after the redirects and GitHub assets, they would add a TTL for a package never installed
		if pathKind == RawFile {
			defer useNpmPackage(r.Context(), esmPath.PackageId())()
		}

		// fix url that is related to `import.meta.url`
		if hasTargetSegment && isExactVersion && pathKind == RawFile && !rawFlag {
			dir := path.Join(npmrc.StoreDir(), esmPath.PackageId())
			if !existsDir(dir) {
				_, err := npmrc.installPackage(esmPath.Package())
				if err != nil {
					writePackageError(w, err)
					return
				}
			}
			pkgRoot := path.Join(dir, "node_modules", esmPath.PkgName)
			if existsFile(path.Join(pkgRoot, target, esmPath.SubPath)) {
				// the target segment is a real directory of the package (e.g. `/pkg@1.0.0/node/foo.wasm`),
				// serve the file as is, redirecting would loop
				esmPath.SubPath = target + "/" + esmPath.SubPath
			} else {
				file := esmPath.SubPath
				if !existsFile(path.Join(pkgRoot, file)) {
					extname := path.Ext(esmPath.SubPath)
					files, err := findFiles(pkgRoot, "", func(fp string) bool {
						return strings.HasSuffix(fp, extname)
					})
					if err != nil {
						writeStatus(w, 500, err.Error())
						return
					}
					file = ""
					if l := len(files); l == 1 {
						file = files[0]
					} else if l > 1 {
						for _, f := range files {
							if strings.HasSuffix(esmPath.SubPath, "/"+f) {
								file = f
								break
							}
						}
						if file == "" {
							for _, f := range files {
								if path.Base(esmPath.SubPath) == path.Base(f) {
									file = f
									break
								}
							}
						}
					}
				}
				if file == "" {
					writeRawNotFound("File not found")
					return
				}
				url := fmt.Sprintf("%s%s/%s@%s/%s", origin, registryPrefix, esmPath.PkgName, esmPath.PkgVersion, file)
				redirect(w, url, true)
				return
			}
		}

		// try to serve package static files if the version is exact
		if isExactVersion {
			// return wasm file as an es6 module when `?module` query is present (requires `top-level-await` support)
			if pathKind == RawFile && strings.HasSuffix(esmPath.SubPath, ".wasm") && query.Has("module") {
				wasmUrl := origin + pathname
				buf := bytes.NewBufferString("/* esm.sh - wasm module */\n")
				buf.WriteString("const data = await fetch(")
				buf.WriteString(strings.TrimSpace(string(utils.MustEncodeJSON(wasmUrl))))
				buf.WriteString(").then(r => r.arrayBuffer());\n")
				buf.WriteString("export default new WebAssembly.Module(data);")
				header.Set("Content-Type", ctJavaScript)
				header.Set("Cache-Control", ccImmutable)
				writeBody(w, buf.Bytes())
				return
			}

			// return css file as a `CSSStyleSheet` object when `?module` query is present
			if pathKind == RawFile && strings.HasSuffix(esmPath.SubPath, ".css") && query.Has("module") {
				filename := path.Join(npmrc.StoreDir(), esmPath.PackageId(), "node_modules", esmPath.PkgName, esmPath.SubPath)
				css, err := os.ReadFile(filename)
				if os.IsNotExist(err) {
					if _, err = npmrc.installPackageContext(r.Context(), esmPath.Package()); err != nil {
						writePackageError(w, err)
						return
					}
					css, err = os.ReadFile(filename)
				}
				if err != nil {
					if os.IsNotExist(err) {
						writeRawNotFound("File Not Found")
						return
					}
					writeStatus(w, 500, err.Error())
					return
				}
				css, err = minify(string(css), esbuild.LoaderCSS, esbuild.ES2022)
				if err != nil {
					writeStatus(w, 500, err.Error())
					return
				}
				buf := bytes.NewBufferString("/* esm.sh - css module */\n")
				buf.WriteString("const stylesheet = new CSSStyleSheet();\n")
				buf.WriteString("stylesheet.replaceSync(")
				buf.WriteString(strings.TrimSuffix(string(utils.MustEncodeJSON(strings.TrimSuffix(string(css), "\n"))), "\n"))
				buf.WriteString(");\n")
				buf.WriteString("export default stylesheet;\n")
				header.Set("Content-Type", ctJavaScript)
				header.Set("Cache-Control", ccImmutable)
				writeBody(w, buf.Bytes())
				return
			}

			// serve package raw files
			if pathKind == RawFile {
				if esmPath.SubPath == "" {
					b := &BuildContext{
						npmrc:   npmrc,
						esmPath: esmPath,
					}
					err = b.install()
					if err != nil {
						writePackageError(w, err)
						return
					}
					entry := b.resolveEntry(esmPath)
					if entry.main == "" {
						writeRawNotFound("File Not Found")
						return
					}
					query := ""
					if rawQuery != "" {
						query = "?" + rawQuery
					}
					// redirect to the 'main' JS file
					redirect(w, fmt.Sprintf("%s/%s%s%s", origin, esmPath.PackageId(), utils.NormalizePathname(entry.main), query), true)
					return
				}

				filename := path.Join(npmrc.StoreDir(), esmPath.PackageId(), "node_modules", esmPath.PkgName, esmPath.SubPath)
				stat, err := os.Lstat(filename)
				if err != nil && os.IsNotExist(err) {
					// if the file does not exist, try to install the package
					_, err = npmrc.installPackage(esmPath.Package())
					if err != nil {
						writePackageError(w, err)
						return
					}
					stat, err = os.Lstat(filename)
				}
				if err != nil {
					if os.IsNotExist(err) {
						// try to resolve the file through package.json exports
						b := &BuildContext{
							npmrc:   npmrc,
							esmPath: esmPath,
						}
						err = b.install()
						if err != nil {
							writePackageError(w, err)
							return
						}
						var entry BuildEntry
						if ext := path.Ext(esmPath.SubPath); len(ext) > 1 && npm.AssetExts[ext[1:]] && b.pkgJson.Exports.Len() > 0 {
							fsys, err := fs.RealFS(fs.RealFSOptions{AbsWorkingDir: b.wd})
							if err != nil {
								writeStatus(w, 500, err.Error())
								return
							}
							pkgDir := fsys.Join(b.wd, "node_modules", esmPath.PkgName)
							pkgName := b.pkgJson.Name
							if b.pkgJson.PkgName != "" {
								pkgName = b.pkgJson.PkgName
							}
							res := resolver.NewResolver(esbuild_config.BuildCall, fsys, esbuild_logger.NewDeferLog(esbuild_logger.DeferLogNoVerboseOrDebug, nil), cache.MakeCacheSet(), &esbuild_config.Options{
								Platform: esbuild_config.PlatformNeutral, PreserveSymlinks: true, TSConfigRaw: "{}",
							})
							if resolved, _ := res.Resolve(pkgDir, pkgName+"/"+esmPath.SubPath, ast.ImportStmt); resolved != nil {
								if subpath, ok := fsys.Rel(pkgDir, resolved.PathPair.Primary.Text); ok && subpath != ".." && !strings.HasPrefix(subpath, "../") {
									entry.main = "./" + subpath
								}
							}
						} else {
							entry = b.resolveEntry(esmPath)
						}
						if entry.main != "" && entry.main != "./"+esmPath.SubPath {
							query := ""
							if rawQuery != "" {
								query = "?" + rawQuery
							}
							// redirect to the resolved path
							redirect(w, fmt.Sprintf("%s/%s%s%s", origin, esmPath.PackageId(), utils.NormalizePathname(entry.main), query), true)
							return
						}
						writeRawNotFound("File Not Found")
						return
					}
					writeStatus(w, 500, err.Error())
					return
				}
				if stat.IsDir() {
					writeRawNotFound("File Not Found")
					return
				}
				// limit the file size up to 50MB
				if stat.Size() > maxAssetFileSize {
					header.Set("Cache-Control", ccImmutable)
					writeStatus(w, 403, "File Too Large")
					return
				}
				jsonVariant := ""
				if strings.HasSuffix(esmPath.SubPath, ".json") {
					jsonVariant = "json"
					if query.Has("module") {
						jsonVariant = "module"
					}
				}
				etag := fmt.Sprintf(`W/"%x-%x%s"`, stat.ModTime().Unix(), stat.Size(), jsonVariant)
				header.Set("Etag", etag)
				header.Set("Cache-Control", ccImmutable)
				if r.Header.Get("If-None-Match") == etag {
					w.WriteHeader(http.StatusNotModified)
					return
				}
				content, err := os.Open(filename)
				if err != nil {
					writeStatus(w, 500, err.Error())
					return
				}
				if endsWith(esmPath.SubPath, ".js", ".mjs", ".cjs") {
					setRawFileContentType(header, ctJavaScript)
				} else if endsWith(esmPath.SubPath, ".ts", ".mts", ".cts", ".tsx") {
					setRawFileContentType(header, ctTypeScript)
				} else {
					setRawFileContentType(header, getContentType(esmPath.SubPath))
				}
				header.Set("Content-Length", fmt.Sprintf("%d", stat.Size()))
				header.Set("Last-Modified", stat.ModTime().UTC().Format(http.TimeFormat))
				if jsonVariant == "module" {
					defer content.Close()
					jsonData, err := io.ReadAll(content)
					if err != nil {
						writeStatus(w, 500, err.Error())
						return
					}
					header.Set("Content-Type", ctJavaScript)
					writeBody(w, concatBytes([]byte("export default "), jsonData))
					return
				}
				writeReader(w, content)
				return
			}

			// serve build/dts files
			if pathKind == EsmBuild || pathKind == EsmSourceMap || pathKind == EsmDts {
				var savePath string
				if asteriskPrefix {
					pathname = "/*" + pathname[1:]
				}
				if pathKind == EsmDts {
					savePath = path.Join("types", pathname)
				} else {
					savePath = path.Join("modules", pathname)
				}
				savePath = normalizeSavePath(savePath)
				f, stat, err := esmStorage.Get(savePath)
				if err != nil {
					if err != storage.ErrNotFound {
						logger.Errorf("storage.get(%s): %v", savePath, err)
						writeStatus(w, 500, "Storage error, please try again")
						return
					} else if pathKind == EsmSourceMap {
						header.Set("Cache-Control", ccImmutable)
						writeStatus(w, 404, "Not found")
						return
					}
				}
				if err == nil {
					header.Set("Last-Modified", stat.ModTime().UTC().Format(http.TimeFormat))
					header.Set("Cache-Control", ccImmutable)
					if pathKind == EsmDts {
						header.Set("Content-Type", ctTypeScript)
					} else if pathKind == EsmSourceMap {
						header.Set("Content-Type", ctJSON)
					} else if strings.HasSuffix(pathname, ".css") {
						header.Set("Content-Type", ctCSS)
					} else {
						header.Set("Content-Type", ctJavaScript)
						// check `?exports` query
						jsIndentSet := set.New[string]()
						if query.Has("exports") {
							for p := range strings.SplitSeq(query.Get("exports"), ",") {
								p = strings.TrimSpace(p)
								if isJsIdentifier(p) {
									jsIndentSet.Add(p)
								}
							}
						}
						exports := jsIndentSet.Values()
						sort.Strings(exports)
						if query.Has("worker") {
							defer f.Close()
							moduleUrl := origin + pathname
							if len(exports) > 0 {
								moduleUrl += "?exports=" + strings.Join(exports, ",")
							}
							writeBody(w, fmt.Appendf(nil,
								`export default function workerFactory(injectOrOptions) { const options = typeof injectOrOptions === "string" ? { inject: injectOrOptions }: injectOrOptions ?? {}; const { inject, name = "%s" } = options; const blob = new Blob(['import * as $module from "%s";', inject].filter(Boolean), { type: "application/javascript" }); return new Worker(URL.createObjectURL(blob), { type: "module", name })}`,
								moduleUrl,
								moduleUrl,
							))
							return
						}
						if len(exports) > 0 {
							defer f.Close()
							xxh := xxhash.New()
							xxh.Write([]byte(strings.Join(exports, ",")))
							savePath = "exports" + strings.TrimSuffix(strings.TrimPrefix(savePath, "modules"), ".mjs") + "_" + base64.RawURLEncoding.EncodeToString(xxh.Sum(nil)) + ".mjs"
							f2, stat, err := esmStorage.Get(savePath)
							if err == nil {
								header.Set("Content-Length", fmt.Sprintf("%d", stat.Size()))
								writeReader(w, f2)
								return
							}
							if err != storage.ErrNotFound {
								logger.Errorf("storage.get(%s): %v", savePath, err)
								writeStatus(w, 500, "Storage error, please try again")
								return
							}
							code, err := io.ReadAll(f)
							if err != nil {
								writeStatus(w, 500, err.Error())
								return
							}
							target := esbuild.ES2022
							// check target in the pathname
							for seg := range strings.SplitSeq(pathname, "/") {
								if t, ok := targets[seg]; ok {
									target = t
									break
								}
							}
							ret, err := treeShake(npmrc, esmPath.Package(), code, exports, target)
							if err != nil {
								writeStatus(w, 500, err.Error())
								return
							}
							// note: the source map is dropped
							go esmStorage.Put(savePath, bytes.NewReader(ret))
							writeBody(w, ret)
							return
						}
					}
					if pathKind == EsmDts {
						defer f.Close()
						buffer, err := io.ReadAll(f)
						if err != nil {
							writeStatus(w, 500, err.Error())
							return
						}
						writeBody(w, bytes.ReplaceAll(buffer, []byte("{ESM_CDN_ORIGIN}"), []byte(origin)))
						return
					}
					header.Set("Content-Length", fmt.Sprintf("%d", stat.Size()))
					writeReader(w, f)
					return
				}
			}
		}

		// determine build target by `?target` query or `User-Agent` header
		var targetFromUA bool
		if target == "" {
			target = strings.ToLower(query.Get("target"))
			targetFromUA = targets[target] == 0
			if targetFromUA {
				target = getBuildTargetByUA(r.UserAgent())
			}
		}

		// redirect to the url with exact package version for `deno` and `denonext` target
		if !isExactVersion && (target == "denonext" || target == "deno") {
			pkgName := esmPath.PkgName
			pkgVersion := esmPath.PkgVersion
			subPath := ""
			qs := ""
			if strings.HasPrefix(pkgName, "@jsr/") {
				pkgName = "jsr/@" + strings.ReplaceAll(pkgName[5:], "__", "/")
			}
			if asteriskPrefix {
				pkgName = "*" + pkgName
			}
			if esmPath.SubPath != "" {
				subPath = "/" + esmPath.SubPath
				// workaround for es5-ext "../#/.." path
				if esmPath.PkgName == "es5-ext" {
					subPath = strings.ReplaceAll(subPath, "/#/", "/%23/")
				}
			}
			if extraQuery != "" {
				pkgVersion += "&" + extraQuery
			}
			if rawQuery != "" {
				qs = "?" + rawQuery
			}
			if targetFromUA {
				appendVaryHeader(header, "User-Agent")
			}
			redirect(w, fmt.Sprintf("%s%s/%s@%s%s%s", origin, registryPrefix, pkgName, pkgVersion, subPath, qs), false)
			return
		}

		// [warning] build args are joined by "\n" into the build path, a control char in a value would collide with other args;
		// each `deps` entry may fetch the registry, so cap the list size
		for _, key := range []string{"alias", "deps", "conditions", "external"} {
			if v := query.Get(key); strings.ContainsFunc(v, unicode.IsControl) || strings.Count(v, ",") >= 64 {
				header.Set("Cache-Control", ccImmutable)
				writeStatus(w, 400, "Invalid "+key+" query")
				return
			}
		}

		// check `?alias` query
		alias := map[string]string{}
		if query.Has("alias") {
			for p := range strings.SplitSeq(query.Get("alias"), ",") {
				p = strings.TrimSpace(p)
				if p != "" {
					name, to := utils.SplitByFirstByte(p, ':')
					name = strings.TrimSpace(name)
					to = strings.TrimSpace(to)
					if name != "" && to != "" && name != esmPath.PkgName {
						alias[name] = to
					}
				}
			}
		}

		// check `?deps` query
		deps := map[string]string{}
		if query.Has("deps") {
			for v := range strings.SplitSeq(query.Get("deps"), ",") {
				v = strings.TrimSpace(v)
				if v != "" {
					esm, _, _, _, _, err := parseEsmPathContext(r.Context(), npmrc, v)
					if err != nil {
						if writePathResolutionError(w, r, err, true) {
							return
						}
						status := 500
						message := err.Error()
						if strings.HasPrefix(message, "invalid") {
							status = 400
							header.Set("Cache-Control", ccImmutable)
						} else if strings.HasSuffix(message, " not found") {
							status = 404
							header.Set("Cache-Control", ccTenMinutes)
						}
						writeStatus(w, status, fmt.Sprintf("Invalid deps query %q: %s", v, message))
						return
					}
					if esm.PkgName != esmPath.PkgName {
						deps[esm.PkgName] = esm.PkgVersion
					}
				}
			}
		}

		// check `?conditions` query
		var conditions []string
		conditionsSet := set.New[string]()
		if query.Has("conditions") {
			for p := range strings.SplitSeq(query.Get("conditions"), ",") {
				p = strings.TrimSpace(p)
				if p != "" && !strings.ContainsRune(p, ' ') && !conditionsSet.Has(p) {
					conditionsSet.Add(p)
					conditions = append(conditions, p)
				}
			}
		}

		// check `?external` query
		external := set.New[string]()
		externalAll := asteriskPrefix
		if !asteriskPrefix && query.Has("external") {
			for p := range strings.SplitSeq(query.Get("external"), ",") {
				p = strings.TrimSpace(p)
				if p == "*" {
					external.Reset()
					externalAll = true
					break
				}
				if p != "" {
					external.Add(p)
				}
			}
		}

		buildArgs := BuildArgs{
			Alias:      alias,
			Conditions: conditions,
			Deps:       deps,
		}
		if !externalAll && external.Len() > 0 {
			buildArgs.External = *external.ReadOnly()
		}

		if xArgs != nil {
			buildArgs = *xArgs
		}

		// build and return the types(.d.ts) file
		if pathKind == EsmDts {
			readDts := func() (content io.ReadCloser, stat storage.Stat, err error) {
				args := ""
				if a := encodeBuildArgs(buildArgs, true); a != "" {
					args = "X-" + a
				}
				pkgDir := esmPath.PackageId()
				if externalAll {
					pkgDir = "*" + pkgDir
				}
				savePath := normalizeSavePath(path.Join("types", pkgDir, args, esmPath.SubPath))
				content, stat, err = esmStorage.Get(savePath)
				return
			}
			content, _, err := readDts()
			if err != nil {
				if err != storage.ErrNotFound {
					writeStatus(w, 500, "Storage error, please try again")
					return
				}
				buildCtx := &BuildContext{
					npmrc:       npmrc,
					logger:      logger,
					metaDB:      metaDB,
					storage:     esmStorage,
					esmPath:     esmPath,
					args:        buildArgs,
					externalAll: externalAll,
					target:      "types",
				}
				waitCtx, cancel := context.WithTimeout(r.Context(), time.Duration(config.BuildWaitTime)*time.Second)
				_, err = buildQueue.Build(waitCtx, buildCtx)
				cancel()
				if r.Context().Err() != nil {
					return
				}
				if errors.Is(err, context.DeadlineExceeded) {
					header.Set("Cache-Control", ccMustRevalidate)
					writeStatus(w, http.StatusRequestTimeout, "timeout, the types are not built yet, please try refreshing the page.")
					return
				}
				if err != nil {
					if err.Error() == "types not found" {
						if isExactVersion {
							header.Set("Cache-Control", ccImmutable)
						} else {
							header.Set("Cache-Control", ccOneDay)
						}
						writeStatus(w, 404, "Types Not Found")
						return
					}
					writePackageError(w, fmt.Errorf("Failed to build types: %w", err))
					return
				}
				content, _, err = readDts()
			}
			if err != nil {
				if err == storage.ErrNotFound {
					if isExactVersion {
						header.Set("Cache-Control", ccImmutable)
					} else {
						header.Set("Cache-Control", ccOneDay)
					}
					writeStatus(w, 404, "Types Not Found")
					return
				}
				writeStatus(w, 500, err.Error())
				return
			}
			defer content.Close()
			buffer, err := io.ReadAll(content)
			if err != nil {
				writeStatus(w, 500, err.Error())
				return
			}
			header.Set("Content-Type", ctTypeScript)
			header.Set("Cache-Control", ccImmutable)
			writeBody(w, bytes.ReplaceAll(buffer, []byte("{ESM_CDN_ORIGIN}"), []byte(origin)))
			return
		}

		if xArgs == nil {
			externalRequire := query.Has("external-require")
			// workaround: force "unocss/preset-icons" to external `require` calls
			if !externalRequire && esmPath.PkgName == "@unocss/preset-icons" {
				externalRequire = true
			}
			buildArgs.ExternalRequire = externalRequire
			buildArgs.KeepNames = query.Has("keep-names")
			buildArgs.IgnoreAnnotations = query.Has("ignore-annotations")
		}

		bundleMode := BundleDefault
		if (query.Has("bundle") && query.Get("bundle") != "false") || query.Has("bundle-all") || query.Has("bundle-deps") || query.Has("standalone") {
			bundleMode = BundleDeps
		} else if query.Has("no-bundle") || query.Get("bundle") == "false" {
			bundleMode = BundleFalse
		}

		dev := query.Has("dev")
		// force react/jsx-dev-runtime and react-refresh into `dev` mode
		if !dev && (((esmPath.PkgName == "react" || esmPath.PkgName == "vue") && stripEntryModuleExt(esmPath.SubPath) == "jsx-dev-runtime") || esmPath.PkgName == "react-refresh") {
			dev = true
		}

		// get build args from the pathname
		if pathKind == EsmBuild {
			if before, ok := strings.CutSuffix(esmPath.SubPath, ".bundle"); ok {
				esmPath.SubPath = before
				bundleMode = BundleDeps
			} else if before, ok := strings.CutSuffix(esmPath.SubPath, ".nobundle"); ok {
				esmPath.SubPath = before
				bundleMode = BundleFalse
			}
			if before, ok := strings.CutSuffix(esmPath.SubPath, ".development"); ok {
				esmPath.SubPath = before
				dev = true
			}
			if before, ok := strings.CutSuffix(esmPath.SubPath, ".js"); ok && hasBuildFlagSuffix(before) {
				esmPath.SubPath = before
			}
			basename := strings.TrimSuffix(path.Base(esmPath.PkgName), ".js")
			switch esmPath.SubPath {
			case basename:
				esmPath.SubPath = ""
			case "__" + basename:
				// the sub-module name is same as the package name
				esmPath.SubPath = basename
			}
		}

		build := &BuildContext{
			npmrc:       npmrc,
			logger:      logger,
			metaDB:      metaDB,
			storage:     esmStorage,
			esmPath:     esmPath,
			args:        buildArgs,
			bundleMode:  bundleMode,
			externalAll: externalAll,
			target:      target,
			dev:         dev,
		}
		// [warning] join a running build without a metadata lookup, every lookup of an unbuilt module is a storage round trip
		var buildMeta *BuildMeta
		ok := false
		if !buildQueue.Has(build.Path()) {
			buildMeta, ok, err = build.Exists()
			if err != nil {
				writeStatus(w, 500, err.Error())
				return
			}
		}
		if !ok {
			waitCtx, cancel := context.WithTimeout(r.Context(), time.Duration(config.BuildWaitTime)*time.Second)
			buildMeta, err = buildQueue.Build(waitCtx, build)
			cancel()
			if r.Context().Err() != nil {
				return
			}
			if errors.Is(err, context.DeadlineExceeded) {
				header.Set("Cache-Control", ccMustRevalidate)
				writeStatus(w, http.StatusRequestTimeout, "timeout, the module is not built yet, please try refreshing the page.")
				return
			}
			if err != nil {
				msg := err.Error()
				if msg == "could not resolve build entry" && pathKind == EsmBuild && isExactVersion && strings.HasSuffix(pathname, ".mjs") && esmPath.SubPath != "" && query.Get("path") == "" {
					defer useNpmPackage(r.Context(), esmPath.PackageId())()
					pkgJson, err := npmrc.installPackageContext(r.Context(), esmPath.Package())
					if err != nil {
						writePackageError(w, err)
						return
					}
					b := &BuildContext{
						wd:          path.Join(npmrc.StoreDir(), esmPath.PackageId()),
						pkgJson:     pkgJson,
						esmPath:     esmPath,
						args:        buildArgs,
						bundleMode:  bundleMode,
						externalAll: externalAll,
						target:      target,
						dev:         dev,
					}
					b.esmPath.SubPath = ""
					entry := b.resolveEntry(b.esmPath)
					if dir := path.Dir(entry.main); entry.main != "" && dir != "." {
						file := path.Join(dir, esmPath.SubPath+".mjs")
						if b.existsPkgFile(file) {
							b.esmPath.SubPath = strings.TrimPrefix(stripEntryModuleExt(file), "./")
							location := &url.URL{Path: b.Path(), RawQuery: r.URL.RawQuery}
							redirect(w, origin+location.String(), true)
							return
						}
					}
				}
				if msg == "could not resolve build entry" || strings.HasSuffix(msg, " not found") || strings.Contains(msg, "is not exported from package") || strings.Contains(msg, "no such file or directory") {
					header.Set("Cache-Control", ccTenMinutes)
					writeStatus(w, 404, msg)
					return
				}
				writeStatus(w, 500, msg)
				return
			}
			// Follow a freshly built version in the default URL immediately.
			invalidateDistTagCacheIfNewer(esmPath.PkgName, esmPath.PkgVersion)
		}

		if buildMeta.CSSEntry != "" {
			url := getCSSEntryRedirectURL(origin, esmPath, buildMeta.CSSEntry)
			redirect(w, url, isExactVersion)
			return
		}

		// redirect to `*.d.ts` file
		if buildMeta.TypesOnly {
			dtsUrl := origin + buildMeta.Dts
			if !noDts {
				header.Set("X-TypeScript-Types", dtsUrl)
			}
			header.Set("Content-Type", ctJavaScript)
			if isExactVersion {
				header.Set("Cache-Control", ccImmutable)
			} else {
				header.Set("Cache-Control", fmt.Sprintf(ccNpmQuery, config.NpmQueryCacheTTL))
			}
			if r.Method == http.MethodHead {
				writeBody(w, []byte{})
				return
			}
			writeBody(w, []byte("export default null;\n"))
			return
		}

		// redirect to package css from `?css`
		if query.Has("css") && esmPath.SubPath == "" {
			if targetFromUA {
				appendVaryHeader(header, "User-Agent")
			}
			if !buildMeta.CSSInJS {
				if isExactVersion {
					header.Set("Cache-Control", ccImmutable)
				} else {
					header.Set("Cache-Control", ccOneDay)
				}
				writeStatus(w, 404, "Package CSS not found")
				return
			}
			url := origin + strings.TrimSuffix(build.Path(), ".mjs") + ".css"
			redirect(w, url, isExactVersion)
			return
		}

		if query.Has("meta") {
			if targetFromUA {
				appendVaryHeader(header, "User-Agent")
			}
			metaJson := map[string]any{
				"name":    esmPath.PkgName,
				"version": esmPath.PkgVersion,
				"module":  build.Path(),
			}
			if esmPath.GhPrefix {
				metaJson["gh"] = true
			}
			if esmPath.PrPrefix {
				metaJson["pr"] = true
			}
			var packageJson *npm.PackageJSON
			if esmPath.SubPath == "" || buildMeta.Imports != nil {
				// gh/pr packages are not in the npm registry
				if esmPath.GhPrefix || esmPath.PrPrefix {
					packageJson, err = npmrc.installPackage(esmPath.Package())
				} else {
					packageJson, err = npmrc.getPackageInfo(esmPath.PkgName, esmPath.PkgVersion)
				}
				if err != nil {
					writePackageError(w, err)
					return
				}
			}
			if esmPath.SubPath == "" {
				var exports []string
				for _, key := range packageJson.Exports.Keys() {
					if strings.HasPrefix(key, "./") && key != "./package.json" {
						exports = append(exports, key)
					}
				}
				metaJson["exports"] = exports
			}
			if buildMeta.Dts != "" {
				metaJson["dts"] = buildMeta.Dts
			}
			if buildMeta.Imports != nil {
				var imports []string
				var peerImports []string
				for _, p := range buildMeta.Imports {
					pkgName := toPackageName(p)
					if _, ok := packageJson.PeerDependencies[pkgName]; ok {
						peerImports = append(peerImports, p)
					} else {
						imports = append(imports, p)
					}
				}
				if len(imports) > 0 {
					metaJson["imports"] = imports
				}
				if len(peerImports) > 0 {
					metaJson["peerImports"] = peerImports
				}
			}
			if buildMeta.CSSInJS {
				metaJson["cssInJS"] = true
			}
			if buildMeta.TypesOnly {
				metaJson["typesOnly"] = true
			}
			integrity := buildMeta.Integrity
			// compute the integrity from the original js if it's not set in the build meta
			if len(buildMeta.Integrity) == 0 || !strings.HasPrefix(buildMeta.Integrity, "sha384-") {
				savePath := build.getSavePath()
				f, _, err := esmStorage.Get(savePath)
				if err != nil {
					logger.Errorf("storage.get(%s): %v", savePath, err)
					writeStatus(w, 500, "Storage error, please try again")
					return
				}
				defer f.Close()
				sha := sha512.New384()
				_, err = io.Copy(sha, f)
				if err != nil {
					writeStatus(w, 500, err.Error())
					return
				}
				integrity = "sha384-" + base64.StdEncoding.EncodeToString(sha.Sum(nil))
				// the cached meta is shared with other requests, don't mutate it
				meta := *buildMeta
				meta.Integrity = integrity
				err = metaDB.Put(build.Path(), encodeBuildMeta(&meta))
				if err != nil {
					writeStatus(w, 500, err.Error())
					return
				}
				cacheLRU.Add(build.Path(), &meta)
			}
			metaJson["integrity"] = integrity
			if isExactVersion {
				header.Set("Cache-Control", ccImmutable)
			} else {
				header.Set("Cache-Control", fmt.Sprintf(ccNpmQuery, config.NpmQueryCacheTTL))
			}
			writeJSON(w, 200, metaJson)
			return
		}

		// check `?exports` query
		jsIdentSet := set.New[string]()
		if query.Has("exports") {
			for p := range strings.SplitSeq(query.Get("exports"), ",") {
				p = strings.TrimSpace(p)
				if isJsIdentifier(p) {
					jsIdentSet.Add(p)
				}
			}
		}
		exports := jsIdentSet.Values()
		sort.Strings(exports)

		// if the path is `ESMBuild`, return the built js/css content
		if pathKind == EsmBuild {
			if esmPath.SubPath != build.esmPath.SubPath {
				buf := &bytes.Buffer{}
				esmPath := build.Path()
				fmt.Fprintf(buf, "export * from \"%s\";\n", esmPath)
				if buildMeta.ExportDefault {
					fmt.Fprintf(buf, "export { default } from \"%s\";\n", esmPath)
				}
				header.Set("Content-Type", ctJavaScript)
				header.Set("Cache-Control", ccImmutable)
				writeBody(w, buf.Bytes())
				return
			}
			savePath := build.getSavePath()
			if strings.HasSuffix(esmPath.SubPath, ".css") && buildMeta.CSSInJS {
				path, _ := utils.SplitByLastByte(savePath, '.')
				savePath = path + ".css"
			}
			f, fi, err := esmStorage.Get(savePath)
			if err != nil {
				if err == storage.ErrNotFound {
					// seems the build output file is not found in the storage
					// let's remove the build meta from the database and clear the cache
					// then re-build the module
					key := build.Path()
					metaDB.Delete(key)
					cacheLRU.Remove(key)
				} else {
					logger.Errorf("storage.get(%s): %v", savePath, err)
				}
				writeStatus(w, 500, "Storage error, please try again")
				return
			}
			header.Set("Last-Modified", fi.ModTime().UTC().Format(http.TimeFormat))
			header.Set("Cache-Control", ccImmutable)
			if strings.HasSuffix(savePath, ".css") {
				header.Set("Content-Type", ctCSS)
			} else if endsWith(savePath, ".map") {
				header.Set("Content-Type", ctJSON)
			} else {
				header.Set("Content-Type", ctJavaScript)
				if query.Has("worker") {
					defer f.Close()
					moduleUrl := origin + build.Path()
					if !buildMeta.CJS && len(exports) > 0 {
						moduleUrl += "?exports=" + strings.Join(exports, ",")
					}
					writeBody(w, fmt.Appendf(nil,
						`export default function workerFactory(injectOrOptions) { const options = typeof injectOrOptions === "string" ? { inject: injectOrOptions }: injectOrOptions ?? {}; const { inject, name = "%s" } = options; const blob = new Blob(['import * as $module from "%s";', inject].filter(Boolean), { type: "application/javascript" }); return new Worker(URL.createObjectURL(blob), { type: "module", name })}`,
						moduleUrl,
						moduleUrl,
					))
					return
				}
				if !noDts && buildMeta.Dts != "" {
					header.Set("X-TypeScript-Types", origin+buildMeta.Dts)
					header.Set("Access-Control-Expose-Headers", "X-TypeScript-Types")
				}
				if !buildMeta.CJS && len(exports) > 0 {
					defer f.Close()
					xxh := xxhash.New()
					xxh.Write([]byte(strings.Join(exports, ",")))
					savePath = "exports" + strings.TrimSuffix(strings.TrimPrefix(savePath, "modules"), ".mjs") + "_" + base64.RawURLEncoding.EncodeToString(xxh.Sum(nil)) + ".mjs"
					f2, stat, err := esmStorage.Get(savePath)
					if err == nil {
						header.Set("Content-Length", fmt.Sprintf("%d", stat.Size()))
						writeReader(w, f2)
						return
					}
					if err != storage.ErrNotFound {
						logger.Errorf("storage.get(%s): %v", savePath, err)
						writeStatus(w, 500, "Storage error, please try again")
						return
					}
					code, err := io.ReadAll(f)
					if err != nil {
						writeStatus(w, 500, err.Error())
						return
					}
					ret, err := treeShake(npmrc, esmPath.Package(), code, exports, targets[target])
					if err != nil {
						writeStatus(w, 500, err.Error())
						return
					}
					go esmStorage.Put(savePath, bytes.NewReader(ret))
					// note: the source map is dropped
					writeBody(w, ret)
					return
				}
			}
			header.Set("Content-Length", fmt.Sprintf("%d", fi.Size()))
			writeReader(w, f)
			return
		}

		buf := &bytes.Buffer{}
		fmt.Fprintf(buf, "/* esm.sh - %s */\n", esmPath.String())

		if query.Has("worker") {
			moduleUrl := origin + build.Path()
			if !buildMeta.CJS && len(exports) > 0 {
				moduleUrl += "?exports=" + strings.Join(exports, ",")
			}
			fmt.Fprintf(buf,
				`export default function workerFactory(injectOrOptions) { const options = typeof injectOrOptions === "string" ? { inject: injectOrOptions }: injectOrOptions ?? {}; const { inject, name = "%s" } = options; const blob = new Blob(['import * as $module from "%s";', inject].filter(Boolean), { type: "application/javascript" }); return new Worker(URL.createObjectURL(blob), { type: "module", name })}`,
				moduleUrl,
				moduleUrl,
			)
		} else {
			if len(buildMeta.Imports) > 0 && !query.Has("exports") {
				for _, dep := range buildMeta.Imports {
					fmt.Fprintf(buf, "import \"%s\";\n", dep)
				}
			}
			esmPath := build.Path()
			if !buildMeta.CJS && len(exports) > 0 {
				esmPath += "?exports=" + strings.Join(exports, ",")
			}
			fmt.Fprintf(buf, "export * from \"%s\";\n", esmPath)
			if buildMeta.ExportDefault && (len(exports) == 0 || slices.Contains(exports, "default")) {
				fmt.Fprintf(buf, "export { default } from \"%s\";\n", esmPath)
			}
			if buildMeta.CJS {
				if i := slices.Index(exports, "default"); i >= 0 {
					exports = slices.Delete(exports, i, i+1)
				}
				if len(exports) > 0 {
					fmt.Fprintf(buf, "import _ from \"%s\";\n", esmPath)
					fmt.Fprintf(buf, "export const { %s } = _;\n", strings.Join(exports, ", "))
				}
			}
			header.Set("X-ESM-Path", esmPath)
			if !noDts && buildMeta.Dts != "" {
				header.Set("X-TypeScript-Types", origin+buildMeta.Dts)
				header.Set("Access-Control-Expose-Headers", "X-ESM-Path, X-TypeScript-Types")
			} else {
				header.Set("Access-Control-Expose-Headers", "X-ESM-Path")
			}
		}

		if targetFromUA {
			appendVaryHeader(header, "User-Agent")
		}
		if isExactVersion {
			header.Set("Cache-Control", ccImmutable)
		} else {
			header.Set("Cache-Control", fmt.Sprintf(ccNpmQuery, config.NpmQueryCacheTTL))
		}
		header.Set("Content-Type", ctJavaScript)
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeBody(w, buf.Bytes())
	})
}

func writePathResolutionError(w http.ResponseWriter, r *http.Request, err error, asJSON bool) bool {
	if r.Context().Err() != nil {
		return true
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	if asJSON {
		writeJSONError(w, http.StatusRequestTimeout, err.Error())
	} else {
		writeStatus(w, http.StatusRequestTimeout, err.Error())
	}
	return true
}

func getOrigin(r *http.Request) string {
	if r.Host == "raw.esm.sh" {
		return "https://raw.esm.sh"
	}
	if config.CdnOrigin != "" {
		return config.CdnOrigin
	}
	proto := "http:"
	if cfVisitor := r.Header.Get("CF-Visitor"); cfVisitor != "" {
		if strings.Contains(cfVisitor, "\"https\"") {
			proto = "https:"
		}
	} else if r.TLS != nil {
		proto = "https:"
	}
	return proto + "//" + r.Host
}

func redirect(w http.ResponseWriter, url string, isMovedPermanently bool) {
	h := w.Header()
	code := http.StatusFound
	if isMovedPermanently {
		code = http.StatusMovedPermanently
		h.Set("Cache-Control", ccImmutable)
	} else {
		h.Set("Cache-Control", fmt.Sprintf(ccNpmQuery, config.NpmQueryCacheTTL))
	}
	h.Set("Location", url)
	w.WriteHeader(code)
}

func errorJS(w http.ResponseWriter, message string) {
	buf := &bytes.Buffer{}
	buf.WriteString("/* esm.sh - error */\n")
	buf.WriteString("throw new Error(")
	buf.Write(utils.MustEncodeJSON(message))
	buf.WriteString(");\n")
	buf.WriteString("export default null;\n")
	h := w.Header()
	h.Set("Content-Type", ctJavaScript)
	h.Set("Cache-Control", ccImmutable)
	writeBody(w, buf.Bytes())
}

func getCSSEntryRedirectURL(origin string, esmPath EsmPath, cssEntry string) string {
	return origin + "/" + esmPath.PackageId() + utils.NormalizePathname(cssEntry)
}
