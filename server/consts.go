package server

const (
	MB                    = 1 << 20
	GB                    = 1 << 30
	maxAssetFileSize      = 50 * MB
	maxPackageTarballSize = 256 * MB
	lruCacheCapacity      = 10000
	// max bytes the "*" replacement can add to the targets of an `exports`/`imports` pattern
	maxAsteriskGrowth = 64 << 10
)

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
