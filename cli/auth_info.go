package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gofrs/flock"
)

func authToken(origin, newToken string) (string, error) {
	dir, err := cliHome()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	// [warning] logins to different servers can update authInfo at the same time.
	lock := flock.New(filepath.Join(dir, "authInfo.lock"), flock.SetPermissions(0600))
	if err := lock.Lock(); err != nil {
		return "", err
	}
	defer lock.Unlock()

	data, err := root.ReadFile("authInfo")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	tokens := make(map[string]string)
	wasJSON := bytes.HasPrefix(bytes.TrimSpace(data), []byte("{"))
	if wasJSON {
		if json.Unmarshal(data, &tokens) != nil || tokens == nil {
			return "", errors.New("invalid ~/.esm.sh/authInfo")
		}
	} else {
		for line := range strings.Lines(string(data)) {
			line = strings.TrimRight(line, "\r\n")
			i := strings.LastIndexByte(line, ':')
			if i <= 0 || i == len(line)-1 || normalizeOrigin(line[:i]) != line[:i] {
				return "", errors.New("invalid ~/.esm.sh/authInfo")
			}
			tokens[line[:i]] = line[i+1:]
		}
	}
	if newToken == "" {
		newToken = tokens[origin]
		if newToken != "" && !wasJSON {
			return newToken, nil
		}
	}
	var legacy string
	if dir, err := os.UserConfigDir(); err == nil {
		legacy = filepath.Join(dir, "esm.sh", "sessions", fmt.Sprintf("%x", sha256.Sum256([]byte(origin))))
	}
	if newToken == "" && legacy != "" {
		data, err := os.ReadFile(legacy)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		newToken = string(data)
	}
	if newToken == "" {
		return "", errors.New("run esm.sh login first")
	}
	tokens[origin] = newToken
	var buf bytes.Buffer
	for _, key := range slices.Sorted(maps.Keys(tokens)) {
		token := tokens[key]
		if key == "" || normalizeOrigin(key) != key || token == "" || strings.ContainsAny(token, ":\r\n") {
			return "", errors.New("invalid origin or token in authInfo")
		}
		fmt.Fprintf(&buf, "%s:%s\n", key, token)
	}
	if err := replaceFile(root, "authInfo", buf.Bytes(), 0600); err != nil {
		return "", err
	}
	if legacy != "" {
		if err := os.Remove(legacy); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("saved authInfo but could not remove the old session: %w", err)
		}
	}
	return newToken, nil
}
