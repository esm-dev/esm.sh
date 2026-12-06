package cli

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/esm-dev/esm.sh/internal/importmap"
	"github.com/gofrs/flock"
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
  value       HTTP or HTTPS origin

Options:
  --help, -h  Show help message
`

var originHost = idna.New(idna.MapForLookup(), idna.BidiRule(), idna.VerifyDNSLength(true))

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
		u.Hostname() == "" || strings.ContainsAny(value, "?#") || (u.EscapedPath() != "" && u.EscapedPath() != "/") {
		return ""
	}
	host := u.Hostname()
	if strings.HasPrefix(u.Host, "[") || strings.Contains(host, ":") {
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.Is6() || !strings.HasPrefix(u.Host, "[") || ip.Zone() != "" {
			return ""
		}
	} else if ascii, err := originHost.ToASCII(host); err != nil || ascii == "." {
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

func readCLIConfig(dir string) (map[string]json.RawMessage, error) {
	settings := make(map[string]json.RawMessage)
	data, err := os.ReadFile(filepath.Join(dir, "config"))
	if errors.Is(err, fs.ErrNotExist) {
		return settings, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &settings); err != nil || settings == nil {
		return nil, errors.New("invalid ~/.esm.sh/config")
	}
	if alias, ok := settings["cdnOrigin"]; ok {
		if _, ok := settings["cdn"]; !ok {
			settings["cdn"] = alias
		}
		delete(settings, "cdnOrigin")
	}
	return settings, nil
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
	var origin string
	json.Unmarshal(settings["cdn"], &origin)
	return cmp.Or(normalizeOrigin(origin), importmap.DefaultCDNOrigin), nil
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
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(settings)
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
	lock := flock.New(filepath.Join(dir, "config.lock"), flock.SetPermissions(0600))
	if err := lock.Lock(); err != nil {
		return err
	}
	defer lock.Unlock()
	settings, err := readCLIConfig(dir)
	if err != nil {
		return err
	}
	if args[0] == "set" {
		origin := normalizeOrigin(args[2])
		if origin == "" {
			origin = importmap.DefaultCDNOrigin
			fmt.Fprintln(os.Stderr, "Invalid CDN origin. Using", origin)
		}
		settings["cdn"], _ = json.Marshal(origin)
	} else {
		if _, ok := settings["cdn"]; !ok {
			return nil
		}
		delete(settings, "cdn")
	}
	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return replaceFile(root, "config", append(data, '\n'), 0600)
}
