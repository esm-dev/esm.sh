package server

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ije/gox/crypto/rand"
)

type ghTestTransport func(*http.Request) (*http.Response, error)

func (f ghTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestListRepoRefs(t *testing.T) {
	refs, err := listGhRepoRefsContext(context.Background(), "https://github.com/esm-dev/esm.sh")
	if err != nil {
		t.Fatal(err)
	}
	var headSha string
	for _, ref := range refs {
		if ref.Ref == "HEAD" {
			headSha = ref.Sha
			break
		}
	}
	if headSha == "" {
		t.Fatal("HEAD not found")
	}
}

func TestListRepoRefsMissingRepo(t *testing.T) {
	_, err := listGhRepoRefsContext(context.Background(), "https://github.com/esm-dev/this-repo-does-not-exist")
	if err == nil || !strings.HasSuffix(err.Error(), " not found") {
		t.Fatalf("expected a not found error, got %v", err)
	}
}

func TestListRepoRefsPeelsTags(t *testing.T) {
	repo := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "init"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "tag", "-a", "v1.0.0", "-m", "v1.0.0"},
		{"tag", "v2.0.0"},
		{"update-ref", "refs/pull/1/head", "HEAD"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	out, err := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	commit := strings.TrimSpace(string(out))
	refs, err := listGhRepoRefsContext(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, ref := range refs {
		got[ref.Ref] = ref.Sha
	}
	for _, ref := range []string{"HEAD", "refs/tags/v1.0.0", "refs/tags/v2.0.0"} {
		if got[ref] != commit {
			t.Errorf("%s -> %q, want commit %s", ref, got[ref], commit)
		}
	}
	if len(got) != 4 {
		t.Errorf("unexpected refs: %v", got)
	}
}

func TestGhInstall(t *testing.T) {
	dir := filepath.Join(os.TempDir(), rand.Hex.String(8))
	defer os.RemoveAll(dir)
	err := ghInstallContext(context.Background(), dir, "esm-dev/esm.sh", "main")
	if err != nil {
		t.Fatal(err)
	}
	if !existsFile(path.Join(dir, "node_modules/esm-dev/esm.sh/README.md")) {
		t.Fatal("README.md not found")
	}
}

func TestGhInstallLimits(t *testing.T) {
	useNegativeCache(t)
	workDir, transport := config.WorkDir, http.DefaultTransport
	config.WorkDir = t.TempDir()
	t.Cleanup(func() {
		config.WorkDir, http.DefaultTransport = workDir, transport
	})
	for _, test := range []struct {
		name     string
		tooLarge bool
	}{
		{"content-length", true},
		{"download", true},
		{"unpacked", true},
		{"valid", false},
		{"invalid", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			requests := 0
			http.DefaultTransport = ghTestTransport(func(r *http.Request) (*http.Response, error) {
				requests++
				tooLarge := test.tooLarge && strings.HasSuffix(r.URL.Path, "/main")
				res := &http.Response{StatusCode: 200, Header: http.Header{}, ContentLength: -1}
				if test.name == "content-length" && tooLarge {
					res.ContentLength = maxPackageTarballSize + 1
					res.Body = io.NopCloser(strings.NewReader(""))
				} else if test.name == "invalid" {
					res.Body = io.NopCloser(strings.NewReader("invalid gzip"))
				} else {
					pr, pw := io.Pipe()
					res.Body = pr
					go func() {
						defer pw.Close()
						level := gzip.BestSpeed
						if test.name == "download" {
							level = gzip.NoCompression
						}
						gz, _ := gzip.NewWriterLevel(pw, level)
						defer gz.Close()
						tw := tar.NewWriter(gz)
						defer tw.Close()
						if err := tw.WriteHeader(&tar.Header{Name: "repo/package.json", Mode: 0644, Size: 2}); err != nil {
							return
						}
						if _, err := tw.Write([]byte("{}")); err != nil {
							return
						}
						if tooLarge {
							if err := tw.WriteHeader(&tar.Header{Name: "repo/large.bin", Mode: 0644, Size: maxPackageTarballSize + 1}); err != nil {
								return
							}
							io.CopyN(tw, zeroReader{}, maxPackageTarballSize+1)
						}
					}()
				}
				return res, nil
			})
			wd := filepath.Join(t.TempDir(), "install")
			repo := "owner/" + test.name
			err := ghInstallContext(context.Background(), wd, repo, "main")
			if test.tooLarge {
				if err != errRepoTooLarge || err.Error() != "repo is too large" {
					t.Fatalf("expected repo size error, got %v", err)
				}
				if err := ghInstallContext(context.Background(), wd, strings.ToUpper(repo), "main"); err != errRepoTooLarge {
					t.Fatalf("expected recorded repo size error, got %v", err)
				}
				if requests != 1 {
					t.Fatalf("recorded repo was fetched again: %d requests", requests)
				}
				if err := ghInstallContext(context.Background(), filepath.Join(t.TempDir(), "other"), repo, "another-tag"); err != nil {
					t.Fatalf("oversized ref blocked another ref: %v", err)
				}
				if requests != 2 {
					t.Fatalf("another ref was not fetched: %d requests", requests)
				}
			} else if test.name == "valid" {
				if err != nil {
					t.Fatal(err)
				}
				if !existsFile(filepath.Join(wd, "node_modules", repo, "package.json")) {
					t.Fatal("package.json not found")
				}
			} else if err == nil || errors.Is(err, errRepoTooLarge) {
				t.Fatalf("expected invalid archive error, got %v", err)
			}
			if err != nil {
				if _, statErr := os.Stat(wd); !os.IsNotExist(statErr) {
					t.Fatalf("partial installation remains: %v", statErr)
				}
			}
		})
	}
	keys, err := negativeCache.delete("gh-too-large:", true)
	if err != nil || len(keys) != 3 {
		t.Fatalf("expected three persistent ref records, got %d: %v", len(keys), err)
	}
}

func TestGhInstallTimeout(t *testing.T) {
	useNegativeCache(t)
	workDir, transport := config.WorkDir, http.DefaultTransport
	config.WorkDir = t.TempDir()
	t.Cleanup(func() {
		config.WorkDir, http.DefaultTransport = workDir, transport
	})
	for _, phase := range []string{"request", "body", "canceled", "parent-deadline"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				http.DefaultTransport = ghTestTransport(func(r *http.Request) (*http.Response, error) {
					if phase == "canceled" {
						t.Fatal("canceled install made a request")
					}
					if phase != "body" {
						<-r.Context().Done()
						return nil, r.Context().Err()
					}
					pr, pw := io.Pipe()
					go func() {
						gz := gzip.NewWriter(pw)
						tw := tar.NewWriter(gz)
						tw.WriteHeader(&tar.Header{Name: "repo/package.json", Mode: 0644, Size: 2})
						tw.Write([]byte("{}"))
						tw.Flush()
						gz.Flush()
						<-r.Context().Done()
						pw.CloseWithError(r.Context().Err())
					}()
					return &http.Response{StatusCode: 200, Header: http.Header{}, ContentLength: -1, Body: pr}, nil
				})
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if phase == "canceled" {
					cancel()
				} else if phase == "parent-deadline" {
					var stop context.CancelFunc
					ctx, stop = context.WithTimeout(ctx, time.Second)
					defer stop()
				}
				wd := filepath.Join(t.TempDir(), "install")
				start := time.Now()
				err := ghInstallContext(ctx, wd, "owner/timeout", "main")
				if phase == "canceled" {
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("expected cancellation, got %v", err)
					}
				} else if phase == "parent-deadline" {
					if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != time.Second {
						t.Fatalf("expected caller deadline, got %v after %v", err, time.Since(start))
					}
				} else if err == nil || err.Error() != "github: install timeout after 30 seconds" || time.Since(start) != ghInstallTimeout {
					t.Fatalf("expected install timeout, got %v after %v", err, time.Since(start))
				}
				if _, err := os.Stat(wd); !os.IsNotExist(err) {
					t.Fatalf("partial installation remains: %v", err)
				}
			})
		})
	}
	if negativeCache.get("gh-too-large:owner/timeout@main") != "" {
		t.Fatal("timed out repo was recorded as too large")
	}
}
