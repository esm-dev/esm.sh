package deno

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/ije/gox/sync"
	"github.com/ije/gox/utils"
)

const Version = "2.9.8"

// [warning] update the checksums with the version, from the `.zip.sha256sum` files of the Deno release
var checksums = map[string]string{
	"aarch64-apple-darwin":      "9f0bf660393da2eaff044cdc7444cb08c73f235849b61d224d825a194ce7c98e",
	"x86_64-apple-darwin":       "4b2f5edd2639b7470f034238b321d7002d8dfb4726d8558f52c17afac370eb2c",
	"aarch64-unknown-linux-gnu": "d49596c20b9788cf8f5d8ddf644103d4bde56ed239753f0bdb92ba9361d51905",
	"x86_64-unknown-linux-gnu":  "e890975bc2549807bbcc0b584ffafda72cc7c93349dd99c80483dd784f6c4609",
	"aarch64-pc-windows-msvc":   "b413b92b735b50c198e8fe3b85af1aa50e29d5f72e229aab701d132286e14cef",
	"x86_64-pc-windows-msvc":    "cba84b26e0df5ae7f74fc66b86a95b866872a86292ebd84fa1e959927edd93bf",
}

var installations sync.Map

func Path(workDir string) string {
	denoPath := filepath.Join(workDir, "bin/deno")
	if runtime.GOOS == "windows" {
		denoPath += ".exe"
	}
	return denoPath
}

func Ensure(denoPath string) error {
	once, _ := installations.LoadOrStore(denoPath, &sync.Once{})
	return once.(*sync.Once).Do(func() error {
		if validateDenoVersion(denoPath, Version) == nil {
			return nil
		}
		dir := filepath.Dir(denoPath)
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
		staging, err := os.MkdirTemp(dir, ".deno-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(staging)
		binary := filepath.Join(staging, filepath.Base(denoPath))
		if err := installDeno(binary, Version); err != nil {
			return err
		}
		if err := validateDenoVersion(binary, Version); err != nil {
			return err
		}
		return os.Rename(binary, denoPath)
	})
}

func installDeno(installPath string, version string) (err error) {
	systemDenoPath, err := exec.LookPath("deno")
	if err == nil && validateDenoVersion(systemDenoPath, version) == nil {
		_, err = utils.CopyFile(systemDenoPath, installPath)
		return
	}

	target, err := getDenoTarget()
	if err != nil {
		return
	}
	url := fmt.Sprintf("https://github.com/denoland/deno/releases/download/v%s/deno-%s.zip", version, target)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return
	}
	defer res.Body.Close()

	if res.StatusCode != 200 {
		return fmt.Errorf("failed to download Deno install package: %s", res.Status)
	}

	installDir := filepath.Dir(installPath)
	zf, err := os.CreateTemp(installDir, ".deno-*.zip")
	if err != nil {
		return
	}
	defer os.Remove(zf.Name())
	defer zf.Close()

	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(zf, hash), res.Body)
	if err != nil {
		return
	}
	// [warning] the binary runs right after the install, never run an unverified download
	if hex.EncodeToString(hash.Sum(nil)) != checksums[target] {
		return fmt.Errorf("checksum mismatch for %s", url)
	}

	zr, err := zip.NewReader(zf, size)
	if err != nil {
		return
	}

	for _, entry := range zr.File {
		if entry.Name == "deno" || entry.Name == "deno.exe" {
			r, err := entry.Open()
			if err != nil {
				return err
			}
			defer r.Close()

			f, err := os.OpenFile(installPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0755)
			if err != nil {
				return err
			}
			if _, err = io.Copy(f, r); err != nil {
				f.Close()
				return err
			}
			return f.Close()
		}
	}

	return errors.New("deno binary not found in the install package")
}

func getDenoTarget() (string, error) {
	var arch string
	var os string

	switch runtime.GOARCH {
	case "arm64":
		arch = "aarch64"
	case "amd64", "386":
		arch = "x86_64"
	default:
		return "", errors.New("unsupported architecture: " + runtime.GOARCH)
	}

	switch runtime.GOOS {
	case "darwin":
		os = "apple-darwin"
	case "linux":
		os = "unknown-linux-gnu"
	case "windows":
		os = "pc-windows-msvc"
	default:
		return "", errors.New("unsupported os: " + runtime.GOOS)
	}

	return arch + "-" + os, nil
}

func validateDenoVersion(denoPath, want string) error {
	cmd := exec.Command(denoPath, "eval", "console.log(Deno.version.deno)")
	cmd.Env = append(os.Environ(), "DENO_NO_UPDATE_CHECK=1")
	output, err := cmd.Output()
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(output)) == want {
		return nil
	}
	return errors.New("invalid deno version: expected " + want)
}
