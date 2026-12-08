package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/esm-dev/esm.sh/internal/importmap"
	"golang.org/x/net/idna"
)

const configHelpMessage = `Manage CLI settings in ~/.esm.sh/config

Usage: esm.sh config [list]
       esm.sh config set <key> <value>
       esm.sh config unset <key>

Examples:
  esm.sh config set cdn https://cdn.example.com
  esm.sh config list
  esm.sh config unset cdn

Arguments:
  key         cdn or cdnOrigin (an alias for cdn)
  value       HTTP or HTTPS origin with a domain name

Options:
  --help, -h  Show help message
`

var originHost = idna.New(idna.MapForLookup(), idna.BidiRule(), idna.VerifyDNSLength(true))
var numericHostSuffix = regexp.MustCompile(`(?i)(^|\.)([0-9]+|0x[0-9a-f]*)\.?$`)
var configEntry = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9_-]*)[ \t]*=[ \t]*("(?:[^"\\]|\\.)*"|[^"#;\n]*)[ \t]*(?:[#;][^\n]*)?(?:\n|$)`)
var escapeConfigValue = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\r", `\r`)

func cliHome() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".esm.sh"), nil
}

func normalizeOrigin(value string) string {
	value = strings.TrimSpace(value)
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil ||
		u.Hostname() == "" || strings.ContainsAny(value, "?#[]") || (u.EscapedPath() != "" && u.EscapedPath() != "/") {
		return ""
	}
	host, err := originHost.ToASCII(u.Hostname())
	if err != nil || host == "." || strings.Contains(host, ":") || numericHostSuffix.MatchString(host) {
		return ""
	}
	if strings.HasSuffix(u.Host, ":") {
		return ""
	}
	if port := u.Port(); port != "" {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return ""
		}
	}
	return u.Scheme + "://" + u.Host
}

func readCLIConfig(dir string) (map[string]string, error) {
	settings := make(map[string]string)
	data, err := os.ReadFile(filepath.Join(dir, "config"))
	if errors.Is(err, fs.ErrNotExist) {
		return settings, nil
	}
	if err != nil {
		return nil, err
	}
	for rest := strings.ReplaceAll(string(data), "\r\n", "\n"); ; {
		rest = strings.TrimLeft(rest, " \t\r\n")
		if rest == "" {
			break
		}
		if rest[0] == '#' || rest[0] == ';' {
			_, rest, _ = strings.Cut(rest, "\n")
			continue
		}
		entry := configEntry.FindStringSubmatch(rest)
		if entry == nil {
			return nil, errors.New("invalid ~/.esm.sh/config: expected key = value")
		}
		value := strings.TrimSpace(entry[2])
		if strings.HasPrefix(value, `"`) {
			value, err = strconv.Unquote(strings.ReplaceAll(value, "\n", `\n`))
			if err != nil {
				return nil, fmt.Errorf("invalid ~/.esm.sh/config value for %s: %w", entry[1], err)
			}
		}
		settings[entry[1]] = value
		rest = rest[len(entry[0]):]
	}
	if alias, ok := settings["cdnOrigin"]; ok {
		if _, ok := settings["cdn"]; !ok {
			settings["cdn"] = alias
		}
		delete(settings, "cdnOrigin")
	}
	return settings, nil
}

func writeCLIConfig(out io.Writer, settings map[string]string) error {
	for _, key := range slices.Sorted(maps.Keys(settings)) {
		value := settings[key]
		if value == "" || strings.ContainsAny(value, `"\#;`) || strings.IndexFunc(value, unicode.IsSpace) >= 0 {
			value = `"` + escapeConfigValue.Replace(value) + `"`
		}
		if _, err := fmt.Fprintf(out, "%s = %s\n", key, value); err != nil {
			return err
		}
	}
	return nil
}

func configuredCDNOrigin() (string, error) {
	dir, err := cliHome()
	if err != nil {
		return "", err
	}
	settings, err := readCLIConfig(dir)
	if err != nil {
		return "", err
	}
	cdn := settings["cdn"]
	if cdn == "" {
		return importmap.DefaultCDNOrigin, nil
	}
	origin := normalizeOrigin(cdn)
	if origin == "" {
		return "", fmt.Errorf("invalid cdn %q in the CLI config, run `esm.sh config set cdn <origin>` to fix it", cdn)
	}
	return origin, nil
}

func setImportMapDefaultCDN(im *importmap.ImportMap) error {
	if im.Config().CDNOrigin() != "" {
		return nil
	}
	origin, err := configuredCDNOrigin()
	im.DefaultCDN = origin
	return err
}

func configCommand(args []string, out io.Writer) error {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprint(out, configHelpMessage)
		return nil
	}
	dir, err := cliHome()
	if err != nil {
		return err
	}
	switch {
	case len(args) == 0 || len(args) == 1 && args[0] == "list":
		settings, err := readCLIConfig(dir)
		if err != nil {
			return err
		}
		return writeCLIConfig(out, settings)
	case len(args) == 3 && args[0] == "set", len(args) == 2 && args[0] == "unset":
		if args[1] != "cdn" && args[1] != "cdnOrigin" {
			return fmt.Errorf("unknown config key %q", args[1])
		}
	default:
		return errors.New(strings.TrimSpace(configHelpMessage))
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	settings, err := readCLIConfig(dir)
	if err != nil {
		return err
	}
	if args[0] == "set" {
		origin := normalizeOrigin(args[2])
		if origin == "" {
			return fmt.Errorf("invalid CDN origin %q", args[2])
		}
		settings["cdn"] = origin
	} else {
		if _, ok := settings["cdn"]; !ok {
			return nil
		}
		delete(settings, "cdn")
	}
	var data bytes.Buffer
	if err := writeCLIConfig(&data, settings); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return replaceFile(root, "config", data.Bytes(), 0600)
}
