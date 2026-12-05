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

const configUsage = `Usage: esm.sh config [list]
       esm.sh config set <key> <value>
       esm.sh config unset <key> <value>`

var originHost = idna.New(idna.MapForLookup(), idna.BidiRule(), idna.VerifyDNSLength(true))

func cliHome() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".esm.sh"), nil
}

func writeSettings(root *os.Root, name string, settings any) error {
	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	return replaceFile(root, name, append(data, '\n'), 0600)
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

type cliConfig map[string]json.RawMessage

func readCLIConfig(dir string) (cliConfig, error) {
	settings := cliConfig{}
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
	return settings, nil
}

func (c cliConfig) cdnOrigin() string {
	var origin string
	json.Unmarshal(c["cdnOrigin"], &origin)
	return cmp.Or(normalizeOrigin(origin), importmap.DefaultCDNOrigin)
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
	return settings.cdnOrigin(), nil
}

func configCommand(args []string, out io.Writer) error {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprintln(out, configUsage)
		return nil
	}
	list := len(args) == 0 || len(args) == 1 && args[0] == "list"
	if !list {
		if len(args) != 3 || (args[0] != "set" && args[0] != "unset") {
			return errors.New(configUsage)
		}
		if args[1] != "cdnOrigin" {
			return fmt.Errorf("unknown config key %q", args[1])
		}
	}
	dir, err := cliHome()
	if err != nil {
		return err
	}
	if !list {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		lock := flock.New(filepath.Join(dir, "config.lock"), flock.SetPermissions(0600))
		if err := lock.Lock(); err != nil {
			return err
		}
		defer lock.Unlock()
	}
	settings, err := readCLIConfig(dir)
	if err != nil {
		return err
	}
	if list {
		settings["cdnOrigin"], _ = json.Marshal(settings.cdnOrigin())
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(settings)
	}
	value := normalizeOrigin(args[2])
	if args[0] == "set" {
		if value == "" {
			value = importmap.DefaultCDNOrigin
			fmt.Fprintln(os.Stderr, "Invalid cdnOrigin. Using", value)
		}
		settings["cdnOrigin"], _ = json.Marshal(value)
	} else {
		if _, ok := settings["cdnOrigin"]; !ok {
			return nil
		}
		if value != settings.cdnOrigin() {
			return errors.New("cdnOrigin does not match the saved value")
		}
		delete(settings, "cdnOrigin")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return writeSettings(root, "config", settings)
}
