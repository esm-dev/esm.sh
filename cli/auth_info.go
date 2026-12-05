package cli

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/gofrs/flock"
)

func authToken(origin, newToken string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, ".esm.sh")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if newToken == "" {
		tokens, err := readAuthInfo(root)
		if err != nil || tokens[origin] != "" {
			return tokens[origin], err
		}
	}
	// [warning] logins to different servers can update authInfo at the same time.
	lock := flock.New(filepath.Join(dir, "authInfo.lock"), flock.SetPermissions(0600))
	if err := lock.Lock(); err != nil {
		return "", err
	}
	defer lock.Unlock()
	tokens, err := readAuthInfo(root)
	if err != nil {
		return "", err
	}
	if newToken == "" && tokens[origin] != "" {
		return tokens[origin], nil
	}
	var legacy string
	if dir, err := os.UserConfigDir(); err == nil {
		legacy = filepath.Join(dir, "esm.sh", "sessions", fmt.Sprintf("%x", sha256.Sum256([]byte(origin))))
	}
	if newToken == "" {
		if legacy != "" {
			data, err := os.ReadFile(legacy)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return "", err
			}
			newToken = string(data)
		}
		if newToken == "" {
			return "", errors.New("run esm.sh login first")
		}
	}
	tokens[origin] = newToken
	data, err := json.MarshalIndent(tokens, "", "  ")
	if err != nil {
		return "", err
	}
	if err := replaceFile(root, "authInfo", append(data, '\n'), 0600); err != nil {
		return "", err
	}
	if legacy != "" {
		if err := os.Remove(legacy); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("saved authInfo but could not remove the old session: %w", err)
		}
	}
	return newToken, nil
}

func readAuthInfo(root *os.Root) (map[string]string, error) {
	tokens := make(map[string]string)
	data, err := root.ReadFile("authInfo")
	if errors.Is(err, fs.ErrNotExist) {
		return tokens, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &tokens); err != nil || tokens == nil {
		return nil, errors.New("invalid ~/.esm.sh/authInfo")
	}
	return tokens, nil
}
