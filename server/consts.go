package server

const (
	MB                    = 1 << 20
	GB                    = 1 << 30
	maxAssetFileSize      = 50 * MB
	maxPackageTarballSize = 256 * MB
	lruCacheCapacity      = 10000
)

// node built-in modules
var nodeBuiltinModules = map[string]bool{
	"assert":              true,
	"assert/strict":       true,
	"async_hooks":         true,
	"buffer":              true,
	"child_process":       true,
	"cluster":             true,
	"console":             true,
	"constants":           true,
	"crypto":              true,
	"dgram":               true,
	"diagnostics_channel": true,
	"dns":                 true,
	"dns/promises":        true,
	"domain":              true,
	"events":              true,
	"fs":                  true,
	"fs/promises":         true,
	"http":                true,
	"http2":               true,
	"https":               true,
	"inspector":           true,
	"inspector/promises":  true,
	"module":              true,
	"net":                 true,
	"os":                  true,
	"path":                true,
	"path/posix":          true,
	"path/win32":          true,
	"perf_hooks":          true,
	"process":             true,
	"punycode":            true,
	"querystring":         true,
	"readline":            true,
	"readline/promises":   true,
	"repl":                true,
	"stream":              true,
	"stream/consumers":    true,
	"stream/promises":     true,
	"stream/web":          true,
	"string_decoder":      true,
	"sys":                 true,
	"timers":              true,
	"timers/promises":     true,
	"tls":                 true,
	"trace_events":        true,
	"tty":                 true,
	"url":                 true,
	"util":                true,
	"util/types":          true,
	"v8":                  true,
	"vm":                  true,
	"wasi":                true,
	"worker_threads":      true,
	"zlib":                true,
}

// css packages
var cssPackages = map[string]string{
	"@unocss/reset":    "tailwind.css",
	"inter-ui":         "inter.css",
	"normalize.css":    "normalize.css",
	"modern-normalize": "modern-normalize.css",
	"reset-css":        "reset.css",
}

// force to use `npm:` specifier for `denonext` target to support node native module or fix `createRequire` issue
var forceNpmSpecifiers = map[string]bool{
	"@achingbrain/ssdp": true,
	"aws-crt":           true,
	"default-gateway":   true,
	"fsevents":          true,
	"lightningcss":      true,
	"re2":               true,
	"zlib-sync":         true,
	"css-tree":          true,
}

// packages that are safe to reserve global `process` variable for browser target
var safeReserveProcessPackages = map[string]bool{
	"react":      true,
	"react-dom":  true,
	"typescript": true,
}
