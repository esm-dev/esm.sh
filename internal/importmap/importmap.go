package importmap

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"sort"
	"strings"
	"sync"

	"github.com/Masterminds/semver/v3"
	"github.com/esm-dev/esm.sh/internal/npm"
	"github.com/ije/gox/term"
	"github.com/ije/gox/utils"
)

const DefaultCDNOrigin = "https://esm.sh"

// Config represents the configuration of an import map.
type Config struct {
	CDN    string `json:"cdn,omitempty"`
	Target string `json:"target,omitempty"`
}

// Imports represents a map of imports.
type Imports struct {
	lock    sync.RWMutex
	imports map[string]string
}

// Len returns the length of the imports map.
func (i *Imports) Len() int {
	i.lock.RLock()
	defer i.lock.RUnlock()
	return len(i.imports)
}

// Keys returns the keys of the imports map.
func (i *Imports) Keys() []string {
	i.lock.RLock()
	defer i.lock.RUnlock()
	keys := make([]string, len(i.imports))
	idx := 0
	for key := range i.imports {
		keys[idx] = key
		idx++
	}
	return keys
}

// Has returns true if the key is in the imports map.
func (i *Imports) Has(specifier string) bool {
	i.lock.RLock()
	defer i.lock.RUnlock()
	_, ok := i.imports[specifier]
	return ok
}

// Get returns the value of the key in the imports map.
func (i *Imports) Get(specifier string) (string, bool) {
	i.lock.RLock()
	defer i.lock.RUnlock()
	url, ok := i.imports[specifier]
	return url, ok
}

// Set sets the value of the key in the imports map.
func (i *Imports) Set(specifier string, url string) {
	i.lock.Lock()
	defer i.lock.Unlock()
	i.imports[specifier] = url
}

// Delete deletes the value of the key in the imports map.
func (i *Imports) Delete(specifier string) {
	i.lock.Lock()
	defer i.lock.Unlock()
	delete(i.imports, specifier)
}

// Range ranges over the imports map.
func (i *Imports) Range(fn func(specifier string, url string) bool) {
	i.lock.RLock()
	defer i.lock.RUnlock()
	for specifier, url := range i.imports {
		if !fn(specifier, url) {
			break
		}
	}
}

// ImportMapJson represents the JSON structure of an import map.
type ImportMapJson struct {
	Config    Config                       `json:"config"`
	Imports   map[string]string            `json:"imports,omitempty"`
	Scopes    map[string]map[string]string `json:"scopes,omitempty"`
	Integrity map[string]string            `json:"integrity,omitempty"`
}

// ImportMap represents an import maps that follows the import maps specification:
// https://developer.mozilla.org/en-US/docs/Web/HTML/Reference/Elements/script/type/importmap
type ImportMap struct {
	DefaultCDN string
	config     Config
	Imports    *Imports
	scopes     map[string]*Imports
	integrity  *Imports
	baseUrl    *url.URL
	lock       sync.RWMutex
}

// Blank creates a new import map with empty imports and scopes.
func Blank() *ImportMap {
	return &ImportMap{
		Imports:   newImports(nil),
		scopes:    make(map[string]*Imports),
		integrity: newImports(nil),
	}
}

// Parse parses an importmap from a JSON string.
func Parse(baseUrl *url.URL, data []byte) (im *ImportMap, err error) {
	var importMapRaw ImportMapJson
	if err = json.Unmarshal(data, &importMapRaw); err != nil {
		return
	}
	scopes := make(map[string]*Imports)
	for scope, imports := range importMapRaw.Scopes {
		if baseUrl != nil {
			if u, err := baseUrl.Parse(scope); err == nil {
				scope = u.String()
			}
		}
		scopes[scope] = newImports(imports)
	}
	im = &ImportMap{
		baseUrl:   baseUrl,
		config:    importMapRaw.Config,
		Imports:   newImports(importMapRaw.Imports),
		scopes:    scopes,
		integrity: newImports(importMapRaw.Integrity),
	}
	return
}

// Config returns the config of the import map.
func (im *ImportMap) Config() Config {
	return im.config
}

// SetConfig sets the config of the import map.
func (im *ImportMap) SetConfig(config Config) {
	im.config = config
}

// Integrity returns the integrity of the import map.
func (im *ImportMap) Integrity() *Imports {
	return im.integrity
}

// SetIntegrity sets the integrity of the import map.
func (im *ImportMap) SetIntegrity(integrity *Imports) {
	im.integrity = integrity
}

// GetScopeImports returns the imports of the given scope.
func (im *ImportMap) GetScopeImports(scope string) (*Imports, bool) {
	im.lock.RLock()
	imports, ok := im.scopes[scope]
	im.lock.RUnlock()
	return imports, ok
}

// SetScopeImports sets the imports of the given scope.
func (im *ImportMap) SetScopeImports(scope string, imports *Imports) {
	im.lock.Lock()
	if imports == nil {
		delete(im.scopes, scope)
	} else {
		im.scopes[scope] = imports
	}
	im.lock.Unlock()
}

func (im *ImportMap) getOrCreateScopeImports(scope string) *Imports {
	im.lock.Lock()
	defer im.lock.Unlock()
	imports, ok := im.scopes[scope]
	if !ok {
		imports = newImports(nil)
		im.scopes[scope] = imports
	}
	return imports
}

// RangeScopes ranges over the scopes of the import map.
func (im *ImportMap) RangeScopes(fn func(scope string, imports *Imports) bool) {
	im.lock.RLock()
	defer im.lock.RUnlock()
	for scope, imports := range im.scopes {
		if !fn(scope, imports) {
			break
		}
	}
}

// Resolve resolves a specifier to a URL.
// It returns the URL and a boolean indicating if the specifier was found.
// This function follows the import maps specification:
// https://developer.mozilla.org/en-US/docs/Web/HTML/Reference/Elements/script/type/importmap
func (im *ImportMap) Resolve(specifier string, referrer *url.URL) (string, bool) {
	var hash string
	specifier, hash = utils.SplitByFirstByte(specifier, '#')
	if hash != "" {
		hash = "#" + hash
	}

	var query string
	specifier, query = utils.SplitByFirstByte(specifier, '?')
	if query != "" {
		query = "?" + query
	}

	if referrer != nil {
		referrerURL := referrer.String()
		var scopeKeys ScopeKeys
		im.RangeScopes(func(scope string, _ *Imports) bool {
			if referrerURL == scope || (strings.HasSuffix(scope, "/") && strings.HasPrefix(referrerURL, scope)) {
				scopeKeys = append(scopeKeys, scope)
			}
			return true
		})
		sort.Sort(scopeKeys)
		for _, scopeKey := range scopeKeys {
			imports, _ := im.GetScopeImports(scopeKey)
			ret, ok := im.resolveWith(specifier, imports)
			if ok {
				return ret + query + hash, true
			}
		}
	}

	ret, ok := im.resolveWith(specifier, im.Imports)
	if ok {
		return ret + query + hash, true
	}

	return specifier + query + hash, false
}

func (im *ImportMap) resolveWith(specifier string, imports *Imports) (string, bool) {
	imports.lock.RLock()
	defer imports.lock.RUnlock()
	if url, ok := imports.imports[specifier]; ok {
		return normalizeUrl(im.baseUrl, url), true
	}
	// [warning] look up the trailing slash keys by the specifier prefixes (longest first),
	// scanning all keys is quadratic with a user supplied import map
	for i := strings.LastIndexByte(specifier, '/'); i >= 0; i = strings.LastIndexByte(specifier[:i], '/') {
		if url, ok := imports.imports[specifier[:i+1]]; ok {
			return normalizeUrl(im.baseUrl, url+specifier[i+1:]), true
		}
	}
	return "", false
}

// ParseImport gets the import metadata from a specifier.
// Currently, it supports the following specifiers:
// - npm:package[@semver][/subpath]
// - jsr:scope/package[@semver][/subpath]
// - github:owner/repo[@<branch|tag|commit>][/subpath]
func (im *ImportMap) ParseImport(specifier string) (meta ImportMeta, err error) {
	imp, err := ParseSpecifier(specifier)
	if err != nil {
		return
	}
	return im.FetchImportMeta(imp)
}

func ParseSpecifier(specifier string) (imp Import, err error) {
	var scopeName string
	if s, ok := strings.CutPrefix(specifier, "gh:"); ok {
		imp.Github = true
		specifier = s
	} else if s, ok := strings.CutPrefix(specifier, "jsr:"); ok {
		imp.Jsr = true
		specifier = s
	} else {
		specifier = strings.TrimPrefix(specifier, "npm:")
	}
	if len(specifier) > 0 && (specifier[0] == '@' || imp.Github) {
		scopeName, specifier = utils.SplitByFirstByte(specifier, '/')
	}
	imp.Name, imp.SubPath = utils.SplitByFirstByte(specifier, '/')
	imp.Name, imp.Version = utils.SplitByFirstByte(imp.Name, '@')
	valid := imp.Name != "" && npm.Naming.Match(imp.Name) && (scopeName == "" || npm.Naming.Match(strings.TrimPrefix(scopeName, "@")))
	if valid && imp.Version != "" && !npm.Versioning.Match(imp.Version) {
		_, e := semver.NewConstraint(imp.Version)
		valid = e == nil
	}
	if !valid {
		err = fmt.Errorf("invalid package name or version: %s", specifier)
		return
	}
	if scopeName != "" {
		imp.Name = scopeName + "/" + imp.Name
	}
	return
}

func (im *ImportMap) FetchImportMeta(imp Import) (meta ImportMeta, err error) {
	return fetchImportMeta(im.CDNOrigin(), imp, im.target())
}

func SpecifierPath(specifier string) (string, error) {
	if specifier == "" {
		return "", fmt.Errorf("specifier is required")
	}
	if strings.Contains(specifier, "://") || strings.HasPrefix(specifier, "esm.sh/") || strings.HasPrefix(specifier, ".") || strings.ContainsAny(specifier, "?#\\") {
		return "", fmt.Errorf("expected a package specifier")
	}
	imp, err := ParseSpecifier(specifier)
	if err != nil {
		return "", err
	}
	if imp.Github || imp.Jsr {
		_, specifier, _ = strings.Cut(specifier, ":")
	} else {
		specifier = strings.TrimPrefix(specifier, "npm:")
	}
	return "/" + imp.RegistryPrefix() + specifier, nil
}

// AddImportFromSpecifier adds an import from a specifier to the import map.
func (im *ImportMap) AddImportFromSpecifier(specifier string, noSRI bool) (warnings []string, errors []error) {
	imp, err := im.ParseImport(specifier)
	if err != nil {
		errors = append(errors, err)
		return
	}
	return im.AddImport(imp, noSRI)
}

// AddImport adds an import to the import map.
func (im *ImportMap) AddImport(imp ImportMeta, noSRI bool) (warnings []string, errors []error) {
	return im.addImport(new(sync.Map), imp, false, nil, noSRI)
}

// addImport adds an import to the import map.
func (im *ImportMap) addImport(mark *sync.Map, imp ImportMeta, indirect bool, targetImports *Imports, noSRI bool) (warnings []string, errors []error) {
	cdnOrigin := im.CDNOrigin()
	cdnScopeImportsMap := im.getOrCreateScopeImports(cdnOrigin + "/")

	imports := im.Imports
	if indirect {
		if targetImports != nil {
			imports = targetImports
		} else {
			imports = cdnScopeImportsMap
		}
	}

	// [warning] key by the target map and the exact version, a conflicting version must still be added to its own scope
	if _, loaded := mark.LoadOrStore([2]any{imports, imp.Specifier(true)}, nil); loaded {
		return
	}

	specifier := imp.Specifier(false)

	moduleUrl := cdnOrigin + "/" + imp.EsmSpecifier() + "/" + im.target() + "/"
	if imp.SubPath != "" {
		moduleUrl += imp.SubPath
	} else {
		moduleUrl += path.Base(imp.npmName())
	}
	if imp.Dev || imp.SubPath == "jsx-dev-runtime" {
		moduleUrl += ".development"
	}
	moduleUrl += ".mjs"

	imports.Set(specifier, moduleUrl)
	if !indirect {
		cdnScopeImportsMap.Delete(specifier)
	}
	if !noSRI {
		if !imp.HasExternalImports() {
			if imp.Integrity != "" {
				im.integrity.Set(moduleUrl, imp.Integrity)
			}
		} else {
			meta, err := im.FetchImportMeta(Import{
				Name:     imp.Name,
				Version:  imp.Version,
				SubPath:  imp.SubPath,
				Github:   imp.Github,
				Jsr:      imp.Jsr,
				Dev:      imp.Dev,
				External: true,
			})
			if err != nil {
				errors = append(errors, err)
				return
			}
			if meta.Integrity != "" {
				im.integrity.Set(moduleUrl, meta.Integrity)
			}
		}
	} else {
		im.integrity.Delete(moduleUrl)
	}

	if imp.HasExternalImports() {
		peerImportsLen := len(imp.PeerImports)
		importsLen := len(imp.Imports)
		allImports := make([]string, len(imp.PeerImports)+len(imp.Imports))
		if peerImportsLen > 0 {
			copy(allImports, imp.PeerImports)
		}
		if importsLen > 0 {
			copy(allImports[peerImportsLen:], imp.Imports)
		}
		results := make([]struct {
			warnings []string
			errors   []error
		}, len(allImports))
		wg := sync.WaitGroup{}
		for i, pathname := range allImports {
			isPeer := i < peerImportsLen
			result := &results[i]
			wg.Go(func() {
				if strings.HasPrefix(pathname, "/node/") {
					// ignore node built-in modules
					return
				}
				depImport, err := ParseEsmPath(pathname)
				if err != nil {
					result.errors = append(result.errors, err)
					return
				}
				// if the dependency is the same as the current import, use the version of the current import
				if depImport.Name == imp.Name {
					depImport.Version = imp.Version
				}
				depImportSpecifier := depImport.Specifier(false)
				addedUrl, exists := im.Imports.Get(depImportSpecifier)
				if !exists {
					addedUrl, exists = cdnScopeImportsMap.Get(depImportSpecifier)
				}
				var targetImports *Imports
				if exists && strings.HasPrefix(addedUrl, cdnOrigin+"/") {
					addedImport, err := ParseEsmPath(addedUrl)
					if err == nil && npm.IsExactVersion(addedImport.Version) {
						if depImport.Version == addedImport.Version {
							return
						}
						if !npm.IsExactVersion(depImport.Version) {
							c, err := semver.NewConstraint(depImport.Version)
							// [warning] IsExactVersion accepts versions that semver rejects (e.g. "1.0.0-a_b"), never MustParse
							if v, e := semver.NewVersion(addedImport.Version); err == nil && e == nil && c.Check(v) {
								return
							}
						}
						if isPeer {
							result.warnings = append(result.warnings, "incorrect peer dependency "+depImport.Name+"@"+addedImport.Version+term.Dim("(unmet "+depImport.Version+")"))
							return
						}
						scope := cdnOrigin + "/" + imp.EsmSpecifier() + "/"
						targetImports = im.getOrCreateScopeImports(scope)
					}
				}
				meta, err := im.FetchImportMeta(depImport)
				if err != nil {
					result.errors = append(result.errors, err)
					return
				}
				result.warnings, result.errors = im.addImport(mark, meta, !isPeer, targetImports, noSRI)
			})
		}
		wg.Wait()
		for _, result := range results {
			warnings = append(warnings, result.warnings...)
			errors = append(errors, result.errors...)
		}
	}

	return
}

func (c Config) CDNOrigin() string {
	cdn := c.CDN
	if strings.HasPrefix(cdn, "https://") || strings.HasPrefix(cdn, "http://") {
		return strings.TrimRight(cdn, "/")
	}
	return ""
}

func (im *ImportMap) CDNOrigin() string {
	return cmp.Or(im.config.CDNOrigin(), im.DefaultCDN, DefaultCDNOrigin)
}

// [warning] the meta and the module url must use the same target, or the integrity won't match the module
func (im *ImportMap) target() string {
	switch v := strings.ToLower(im.config.Target); v {
	case "es2015", "es2016", "es2017", "es2018", "es2019", "es2020", "es2021", "es2022", "es2023", "es2024", "esnext":
		return v
	}
	return "es2022"
}

// MarshalJSON implements the json.Marshaler interface.
func (im *ImportMap) MarshalJSON() ([]byte, error) {
	return []byte(im.FormatJSON(0)), nil
}

// FormatJSON formats the import map as a JSON string.
func (im *ImportMap) FormatJSON(indent int) string {
	buf := strings.Builder{}
	indentStr := bytes.Repeat([]byte{' ', ' '}, indent+1)
	buf.Write(indentStr[0 : 2*indent])
	buf.WriteString("{\n")
	if cf := im.config; cf.CDN != "" || cf.Target != "" {
		buf.Write(indentStr)
		buf.WriteString("\"config\": {\n")
		if cf.CDN != "" {
			buf.Write(indentStr)
			buf.WriteString("  \"cdn\": ")
			formatString(&buf, cf.CDN)
			if cf.Target != "" {
				buf.WriteString(",\n")
			} else {
				buf.WriteByte('\n')
			}
		}
		if cf.Target != "" {
			buf.Write(indentStr)
			buf.WriteString("  \"target\": ")
			formatString(&buf, cf.Target)
			buf.WriteByte('\n')
		}
		buf.Write(indentStr)
		buf.WriteString("},\n")
	}
	buf.Write(indentStr)
	buf.WriteString("\"imports\": {")
	if im.Imports.Len() > 0 {
		buf.WriteByte('\n')
		formatMap(&buf, im.Imports, indent+2)
		buf.Write(indentStr)
		buf.WriteByte('}')
	} else {
		buf.WriteByte('}')
	}
	scopes := make([]string, 0, len(im.scopes))
	if len(im.scopes) > 0 {
		for key, imports := range im.scopes {
			if imports.Len() > 0 {
				scopes = append(scopes, key)
			}
		}
	}
	sort.Strings(scopes)
	if len(scopes) > 0 {
		buf.WriteString(",\n")
		buf.Write(indentStr)
		buf.WriteString("\"scopes\": {\n")
		i := 0
		for _, scope := range scopes {
			imports, _ := im.GetScopeImports(scope)
			if imports.Len() == 0 {
				continue
			}
			buf.Write(indentStr)
			buf.WriteString("  ")
			formatString(&buf, scope)
			buf.WriteString(": {\n")
			formatMap(&buf, imports, indent+3)
			buf.Write(indentStr)
			buf.WriteString("  }")
			if len(scopes) > 1 && i < len(scopes)-1 {
				buf.WriteByte(',')
			}
			buf.WriteByte('\n')
			i++
		}
		buf.Write(indentStr)
		buf.WriteByte('}')
	}
	if im.integrity.Len() > 0 {
		buf.WriteString(",\n")
		buf.Write(indentStr)
		buf.WriteString("\"integrity\": {\n")
		formatMap(&buf, im.integrity, indent+2)
		buf.Write(indentStr)
		buf.WriteByte('}')
	}
	buf.WriteByte('\n')
	buf.Write(indentStr[0 : 2*indent])
	buf.WriteByte('}')
	return buf.String()
}

func formatMap(buf *strings.Builder, m *Imports, indent int) {
	keys := m.Keys()
	sort.Strings(keys)
	indentStr := bytes.Repeat([]byte{' ', ' '}, indent)
	written := false
	for _, key := range keys {
		value, ok := m.Get(key)
		if !ok || value == "" {
			continue
		}
		if written {
			buf.WriteString(",\n")
		}
		buf.Write(indentStr)
		formatString(buf, key)
		buf.WriteString(": ")
		formatString(buf, value)
		written = true
	}
	if written {
		buf.WriteByte('\n')
	}
}

func formatString(buf *strings.Builder, value string) {
	data, _ := json.Marshal(value)
	buf.Write(data)
}

func newImports(imports map[string]string) *Imports {
	if imports == nil {
		imports = map[string]string{}
	}
	return &Imports{imports: imports}
}

func normalizeUrl(baseUrl *url.URL, path string) string {
	if strings.HasPrefix(path, "./") || strings.HasPrefix(path, "../") {
		ref, err := url.Parse(path)
		if err != nil {
			return path
		}
		if baseUrl == nil {
			baseUrl = &url.URL{Scheme: "file", Path: "/"}
		}
		return baseUrl.ResolveReference(ref).String()
	}
	return path
}
