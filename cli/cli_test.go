package cli

import (
	"bytes"
	"flag"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestCommandExitStatus(t *testing.T) {
	if os.Getenv("ESM_CLI_COMMAND_TEST") == "1" {
		os.Args = append(os.Args[:1], os.Args[slices.Index(os.Args, "--")+1:]...)
		flag.CommandLine = flag.NewFlagSet("esm.sh", flag.ExitOnError)
		Run()
		os.Exit(0)
	}
	for _, tc := range []struct {
		args []string
		html string
		err  string
	}{
		{args: []string{"init", "--help"}},
		{args: []string{"init", "one", "two"}, err: initUsage},
		{args: []string{"add", "--no-prompt", "invalid package"}, err: "Failed to add imports"},
		{args: []string{"tidy"}, err: "index.html not found"},
		{args: []string{"tidy"}, html: `<script type="importmap">invalid</script>`, err: "invalid importmap script"},
		{args: []string{"add", "--help"}},
		{args: []string{"tidy", "--help"}},
		{args: []string{"serve", "--help"}},
		{args: []string{"serve", "one", "two"}, err: "Usage: esm.sh serve"},
		{args: []string{"purge", "--help"}},
		{args: []string{"purge"}, err: "Usage: esm.sh purge <package|url>"},
	} {
		t.Run(strings.Join(tc.args, " ")+tc.html, func(t *testing.T) {
			t.Chdir(t.TempDir())
			if tc.html != "" {
				if err := os.WriteFile("index.html", []byte(tc.html), 0644); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestCommandExitStatus$", "--"}, tc.args...)...)
			cmd.Env = append(os.Environ(), "ESM_CLI_COMMAND_TEST=1")
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			err := cmd.Run()
			if tc.err == "" {
				if err != nil {
					t.Fatalf("help failed: %v: %s", err, &stderr)
				}
			} else if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 || !strings.Contains(stderr.String(), tc.err) {
				t.Fatalf("expected exit 1 and %q on stderr, got %v: %s", tc.err, err, &stderr)
			}
		})
	}
}

func TestInitNamedWebsite(t *testing.T) {
	t.Chdir(t.TempDir())
	args := []string{"arts & crafts"}
	if err := initCommand(args, os.Stdout); err != nil {
		t.Fatal(err)
	}
	const path = "arts & crafts/index.html"
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "<title>arts &amp; crafts</title>") {
		t.Fatalf("unexpected starter: %s (%v)", data, err)
	}
	if err := os.WriteFile(path, []byte("edited"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := initCommand(args, os.Stdout); !os.IsExist(err) {
		t.Fatalf("expected an existing directory error, got %v", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "edited" {
		t.Fatal("existing site changed", err)
	}
}
