package server

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/esm-dev/esm.sh/internal/storage"
	"github.com/ije/gox/term"
	"github.com/ije/gox/utils"
)

var (
	// global config
	config *Config
)

// Config represents the configuration of esm.sh server.
type Config struct {
	WebsiteHost        string `json:"websiteHost"`
	GitHubClientID     string `json:"githubClientId"`
	GitHubClientSecret string `json:"githubClientSecret"`
	CloudflareZoneID   string `json:"cloudflareZoneId"`
	CloudflareAPIToken string `json:"cloudflareApiToken"`

	Port                uint16                       `json:"port"`
	TlsPort             uint16                       `json:"tlsPort"`
	CdnOrigin           string                       `json:"cdnOrigin"`
	CustomLandingPage   LandingPageOptions           `json:"customLandingPage"`
	WorkDir             string                       `json:"workDir"`
	CorsAllowOrigins    []string                     `json:"corsAllowOrigins"`
	TrustedProxies      []netip.Prefix               `json:"trustedProxies"`
	AllowList           AllowList                    `json:"allowList"`
	BanList             BanList                      `json:"banList"`
	BuildConcurrency    uint16                       `json:"buildConcurrency"`
	BuildWaitTime       uint16                       `json:"buildWaitTime"`
	BuildTimeout        uint16                       `json:"buildTimeout"`
	Storage             storage.StorageOptions       `json:"storage"`
	LogDir              string                       `json:"logDir"`
	LogLevel            string                       `json:"logLevel"`
	AccessLog           bool                         `json:"accessLog"`
	NpmRegistry         string                       `json:"npmRegistry"`
	NpmBackupRegistry   string                       `json:"npmBackupRegistry"`
	NpmToken            string                       `json:"npmToken"`
	NpmUser             string                       `json:"npmUser"`
	NpmPassword         string                       `json:"npmPassword"`
	NpmScopedRegistries map[string]NpmRegistryConfig `json:"npmScopedRegistries"`
	NpmQueryCacheTTL    uint32                       `json:"npmQueryCacheTTL"`
	NpmStoreTTL         uint32                       `json:"npmStoreTTL"`
	MinifyRaw           json.RawMessage              `json:"minify"`
	SourceMapRaw        json.RawMessage              `json:"sourceMap"`
	CompressRaw         json.RawMessage              `json:"compress"`
	PurgeAPI            struct {
		EnableRaw          json.RawMessage `json:"enable"`
		GitHubClientID     string          `json:"githubClientId"`
		GitHubClientSecret string          `json:"githubClientSecret"`
		CloudflareZoneID   string          `json:"cloudflareZoneId"`
		CloudflareAPIToken string          `json:"cloudflareApiToken"`
	} `json:"purgeAPI"`
	PurgeDisabled  bool `json:"-"`
	PurgeAnonymous bool `json:"-"`
	Minify         bool `json:"-"`
	SourceMap      bool `json:"-"`
	Compress       bool `json:"-"`
}

type NpmRegistryConfig struct {
	Registry       string `json:"registry"`
	BackupRegistry string `json:"backupRegistry"`
	Token          string `json:"token"`
	User           string `json:"user"`
	Password       string `json:"password"`
}

type LandingPageOptions struct {
	Origin string   `json:"origin"`
	Assets []string `json:"assets"`
}

type BanList struct {
	Packages []string   `json:"packages"`
	Scopes   []BanScope `json:"scopes"`
}

type BanScope struct {
	Name     string   `json:"name"`
	Excludes []string `json:"excludes"`
}

type AllowList struct {
	Packages []string `json:"packages"`
	Scopes   []string `json:"scopes"`
}

// LoadConfig loads config from the given file. Panic if failed to load.
func LoadConfig(filename string) (*Config, error) {
	data, err := os.ReadFile(filename)
	if err != nil {
		return nil, fmt.Errorf("fail to read config file: %w", err)
	}

	// the documented config.example.jsonc has comments
	var config Config
	err = json.Unmarshal(stripJSONC(data), &config)
	if err != nil {
		return nil, fmt.Errorf("fail to parse config: %w", err)
	}
	if config.WorkDir != "" && !filepath.IsAbs(config.WorkDir) {
		config.WorkDir, err = filepath.Abs(config.WorkDir)
		if err != nil {
			return nil, fmt.Errorf("fail to get absolute path of the work directory: %w", err)
		}
	}
	normalizeConfig(&config)
	return &config, nil
}

func DefaultConfig() *Config {
	config := &Config{}
	normalizeConfig(config)
	return config
}

func normalizeConfig(config *Config) {
	if config.Port == 0 {
		config.Port = 80
	}
	if config.CdnOrigin == "" {
		config.CdnOrigin = os.Getenv("CDN_ORIGIN")
	}
	if origin := config.CdnOrigin; origin != "" {
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			fmt.Println(term.Red("[error] invalid cdn origin: " + origin))
			config.CdnOrigin = ""
		} else {
			config.CdnOrigin = u.Scheme + "://" + u.Host
		}
	}
	if config.WorkDir == "" {
		if v := os.Getenv("ESMDIR"); v != "" && existsDir(v) {
			config.WorkDir = v
		} else {
			homeDir, err := os.UserHomeDir()
			if err != nil {
				homeDir = "/home"
			}
			config.WorkDir = path.Join(homeDir, ".esmd")
		}
	}
	if v := os.Getenv("CORS_ALLOW_ORIGINS"); v != "" {
		for p := range strings.SplitSeq(v, ",") {
			orig := strings.TrimSpace(p)
			if orig != "" {
				u, e := url.Parse(orig)
				if e == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
					config.CorsAllowOrigins = append(config.CorsAllowOrigins, u.Scheme+"://"+u.Host)
				}
			}
		}
	}
	if config.CustomLandingPage.Origin == "" {
		v := os.Getenv("CUSTOM_LANDING_PAGE_ORIGIN")
		if v != "" {
			config.CustomLandingPage.Origin = v
			if v := os.Getenv("CUSTOM_LANDING_PAGE_ASSETS"); v != "" {
				a := strings.SplitSeq(v, ",")
				for p := range a {
					p = strings.TrimSpace(p)
					if p != "" {
						config.CustomLandingPage.Assets = append(config.CustomLandingPage.Assets, p)
					}
				}
			}
		}
	}
	if origin := config.CustomLandingPage.Origin; origin != "" {
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			fmt.Println(term.Red("[error] invalid custom landing page origin: " + origin))
			config.CustomLandingPage = LandingPageOptions{}
		} else {
			config.CustomLandingPage.Origin = u.Scheme + "://" + u.Host
		}
	}
	if config.BuildConcurrency == 0 {
		config.BuildConcurrency = uint16(runtime.GOMAXPROCS(0))
	}
	if config.BuildWaitTime == 0 {
		config.BuildWaitTime = 30 // seconds
	}
	if config.BuildTimeout == 0 {
		config.BuildTimeout = 600 // seconds
	}
	if config.Storage.Type == "" {
		storageType := os.Getenv("STORAGE_TYPE")
		if storageType == "" {
			storageType = "fs"
		}
		config.Storage.Type = storageType
	}
	if config.Storage.Endpoint == "" {
		storageEndpint := os.Getenv("STORAGE_ENDPOINT")
		if storageEndpint == "" {
			storageEndpint = path.Join(config.WorkDir, "storage")
		}
		config.Storage.Endpoint = storageEndpint
	}
	if config.Storage.Region == "" {
		config.Storage.Region = os.Getenv("STORAGE_REGION")
	}
	if config.Storage.AccessKeyID == "" {
		config.Storage.AccessKeyID = os.Getenv("STORAGE_ACCESS_KEY_ID")
	}
	if config.Storage.SecretAccessKey == "" {
		config.Storage.SecretAccessKey = os.Getenv("STORAGE_SECRET_ACCESS_KEY")
	}
	if config.Storage.CacheDir != "" {
		config.Storage.MetaCacheFile = path.Join(config.WorkDir, "meta-cache.db")
	}
	if config.LogDir == "" {
		config.LogDir = path.Join(config.WorkDir, "log")
	}
	if config.LogLevel == "" {
		config.LogLevel = os.Getenv("LOG_LEVEL")
		if config.LogLevel == "" {
			config.LogLevel = "info"
		}
	}
	if !config.AccessLog {
		config.AccessLog = os.Getenv("ACCESS_LOG") == "true"
	}
	if config.NpmRegistry != "" {
		if isHttpSpecifier(config.NpmRegistry) {
			config.NpmRegistry = strings.TrimRight(config.NpmRegistry, "/") + "/"
		}
	} else {
		v := os.Getenv("NPM_REGISTRY")
		if v != "" && isHttpSpecifier(v) {
			config.NpmRegistry = strings.TrimRight(v, "/") + "/"
		} else {
			config.NpmRegistry = npmRegistry
		}
	}
	if config.NpmBackupRegistry != "" {
		backup := strings.TrimRight(config.NpmBackupRegistry, "/") + "/"
		if !isHttpSpecifier(backup) || backup == config.NpmRegistry {
			fmt.Println(term.Red("[error] npm backup registry must be an http(s) url other than the npm registry: " + config.NpmBackupRegistry))
			backup = ""
		}
		config.NpmBackupRegistry = backup
	}
	if config.NpmToken == "" {
		config.NpmToken = os.Getenv("NPM_TOKEN")
	}
	if config.NpmUser == "" {
		config.NpmUser = os.Getenv("NPM_USER")
	}
	if config.NpmPassword == "" {
		config.NpmPassword = os.Getenv("NPM_PASSWORD")
	}
	if len(config.NpmScopedRegistries) > 0 {
		regs := make(map[string]NpmRegistryConfig)
		for scope, rc := range config.NpmScopedRegistries {
			if strings.HasPrefix(scope, "@") && isHttpSpecifier(rc.Registry) {
				rc.Registry = strings.TrimRight(rc.Registry, "/") + "/"
				if rc.BackupRegistry != "" {
					backup := strings.TrimRight(rc.BackupRegistry, "/") + "/"
					if !isHttpSpecifier(backup) || backup == rc.Registry {
						fmt.Printf("[error] invalid npm backup registry for scope %s: %s\n", scope, rc.BackupRegistry)
						backup = ""
					}
					rc.BackupRegistry = backup
				}
				regs[scope] = rc
			} else {
				fmt.Printf("[error] invalid npm registry for scope %s: %s\n", scope, rc.Registry)
			}
		}
		config.NpmScopedRegistries = regs
	}
	if config.NpmQueryCacheTTL == 0 {
		config.NpmQueryCacheTTL = 600
		if v := os.Getenv("NPM_QUERY_CACHE_TTL"); v != "" {
			if i, err := strconv.ParseUint(v, 10, 32); err == nil {
				config.NpmQueryCacheTTL = uint32(i)
			}
		}
	}
	if config.NpmStoreTTL == 0 {
		config.NpmStoreTTL = 86400
		if v := os.Getenv("NPM_STORE_TTL"); v != "" {
			if i, err := strconv.ParseUint(v, 10, 32); err == nil && i > 0 {
				config.NpmStoreTTL = uint32(i)
			}
		}
	}
	for _, rules := range [][]string{config.AllowList.Packages, config.AllowList.Scopes, config.BanList.Packages} {
		for i, rule := range rules {
			if strings.HasPrefix(rule, "gh/") {
				rules[i] = strings.ToLower(rule)
			}
		}
	}
	for i, scope := range config.BanList.Scopes {
		if strings.HasPrefix(scope.Name, "gh/") {
			config.BanList.Scopes[i].Name = strings.ToLower(scope.Name)
			for j, exclude := range scope.Excludes {
				scope.Excludes[j] = strings.ToLower(exclude)
			}
		}
	}
	config.WebsiteHost = strings.ToLower(strings.TrimSuffix(cmp.Or(config.WebsiteHost, os.Getenv("WEBSITE_HOST"), "localhost"), "."))
	// [warning] `purgeAPI.*` and `PURGE_*` are deprecated but still read, so older configs keep working.
	legacy := &config.PurgeAPI
	config.GitHubClientID = cmp.Or(config.GitHubClientID, legacy.GitHubClientID, os.Getenv("GITHUB_CLIENT_ID"), os.Getenv("PURGE_GITHUB_CLIENT_ID"))
	config.GitHubClientSecret = cmp.Or(config.GitHubClientSecret, legacy.GitHubClientSecret, os.Getenv("GITHUB_CLIENT_SECRET"), os.Getenv("PURGE_GITHUB_CLIENT_SECRET"))
	config.CloudflareZoneID = cmp.Or(config.CloudflareZoneID, legacy.CloudflareZoneID, os.Getenv("CLOUDFLARE_ZONE_ID"), os.Getenv("PURGE_CLOUDFLARE_ZONE_ID"))
	config.CloudflareAPIToken = cmp.Or(config.CloudflareAPIToken, legacy.CloudflareAPIToken, os.Getenv("CLOUDFLARE_API_TOKEN"), os.Getenv("PURGE_CLOUDFLARE_API_TOKEN"))
	config.PurgeDisabled = bytes.Equal(legacy.EnableRaw, []byte("false")) || os.Getenv("PURGE_CACHE") == "false"
	config.PurgeAnonymous = bytes.Equal(legacy.EnableRaw, []byte("true")) || os.Getenv("PURGE_CACHE") == "true"
	config.Compress = !(bytes.Equal(config.CompressRaw, []byte("false")) || os.Getenv("COMPRESS") == "false")
	config.SourceMap = !(bytes.Equal(config.SourceMapRaw, []byte("false")) || (os.Getenv("SOURCEMAP") == "false" || os.Getenv("SOURCE_MAP") == "false"))
	config.Minify = !(bytes.Equal(config.MinifyRaw, []byte("false")) || os.Getenv("MINIFY") == "false")
}

// extractPackageName Will take a packageName as input extract key parts and return them
//
// moduleName        e.g. @github/faker[@1.0.0]/submodule
// packageId         e.g. @github/faker[@1.0.0]
// scope             e.g. @github
// name              e.g. faker
// version           e.g. [@1.0.0]
func extractPackageName(moduleName string) (packageId string, scope string, name string, version string) {
	// [warning] a pkg.pr.new build follows the rules of its npm package, a github repo is matched in lowercase as
	// `gh/owner/repo` with the `gh/owner` scope
	moduleName = strings.TrimPrefix(moduleName, "pr/")
	rest, gh := strings.CutPrefix(moduleName, "gh/")
	if gh {
		moduleName = "@" + strings.ToLower(rest)
	}
	paths := strings.Split(moduleName, "/")
	if strings.HasPrefix(moduleName, "@") && len(paths) > 1 {
		packageId = paths[0] + "/" + paths[1]
		scope = paths[0]
		name, version = utils.SplitByFirstByte(paths[1], '@')
	} else {
		// the package has no scope prefix
		packageId = paths[0]
		name, version = utils.SplitByFirstByte(packageId, '@')
	}
	if gh && scope != "" {
		packageId, scope = "gh/"+packageId[1:], "gh/"+scope[1:]
	}
	return
}

func (allowList *AllowList) IsEmpty() bool {
	return len(allowList.Packages) == 0 && len(allowList.Scopes) == 0
}

// IsPackageAllowed Checking if the package is allowed.
// The `packages` list is the highest priority allow rule to match,
// so the `includes` list in the `scopes` list won't take effect if the package is allowed in `packages` list
func (allowList *AllowList) IsPackageAllowed(moduleName string) bool {
	if allowList.IsEmpty() {
		return true
	}

	packageId, scope, name, _ := extractPackageName(moduleName)

	if slices.Contains(allowList.Packages, packageId) || (scope != "" && slices.Contains(allowList.Packages, scope+"/"+name)) || (scope == "" && slices.Contains(allowList.Packages, name)) {
		return true
	}

	return slices.Contains(allowList.Scopes, scope)
}

// IsPackageBanned Checking if the package is banned.
// The `packages` list is the highest priority ban rule to match,
// so the `excludes` list in the `scopes` list won't take effect if the package is banned in `packages` list
func (banList *BanList) IsPackageBanned(moduleName string) bool {
	if banList.IsEmpty() {
		return false
	}

	packageId, scope, name, version := extractPackageName(moduleName)

	if slices.Contains(banList.Packages, packageId) || (scope != "" && slices.Contains(banList.Packages, scope+"/"+name)) || (scope == "" && slices.Contains(banList.Packages, name)) {
		return true
	}

	if scope != "" {
		for _, s := range banList.Scopes {
			if scope == s.Name {
				return !slices.Contains(s.Excludes, name) && !(version != "" && slices.Contains(s.Excludes, name+"@"+version))
			}
		}
	}

	return false
}

func (banList *BanList) IsEmpty() bool {
	return len(banList.Packages) == 0 && len(banList.Scopes) == 0
}

func init() {
	config = DefaultConfig()
}
