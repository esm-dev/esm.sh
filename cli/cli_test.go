package cli

import (
	"bufio"
	"bytes"
	"flag"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/esm-dev/esm.sh/internal/website"
)

func TestBufferedMenuKeys(t *testing.T) {
	input := bufio.NewReader(strings.NewReader("\x1b[B\n\x1bOA\rp\x1b"))
	if _, err := input.Peek(1); err != nil {
		t.Fatal(err)
	}
	raw := termRaw{input: input}
	for _, want := range []byte{'B', '\r', 'A', '\r', 'p', 27} {
		if got := raw.Next(); got != want {
			t.Fatalf("got key %q, want %q", got, want)
		}
	}
}

func TestCommandExitStatus(t *testing.T) {
	if os.Getenv("ESM_CLI_COMMAND_TEST") == "1" {
		os.Args = append(os.Args[:1], os.Args[slices.Index(os.Args, "--")+1:]...)
		flag.CommandLine = flag.NewFlagSet("esm.sh", flag.ExitOnError)
		Run()
		os.Exit(0)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	os.Mkdir(filepath.Join(home, ".esm.sh"), 0700)
	if err := os.WriteFile(filepath.Join(home, ".esm.sh", "config"), []byte("cdn = https://cdn.example\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		html string
		err  string
	}{
		{args: []string{"init", "one", "two"}, err: "Usage: esm.sh init"},
		{args: []string{"init", ""}, err: "expected an app name"},
		{args: []string{"init", "--template", "unknown"}, err: "unknown template"},
		{args: []string{"init", "--tailwindcss=unknown"}, err: "invalid boolean value"},
		{args: []string{"add", "--no-prompt", "invalid package"}, err: "Failed to add imports"},
		{args: []string{"tidy"}, err: "index.html not found"},
		{args: []string{"tidy"}, html: `<script type="importmap">invalid</script>`, err: "invalid importmap script"},
		{args: []string{"serve", "one", "two"}, err: "Usage: esm.sh serve"},
		{args: []string{"purge"}, err: "Usage: esm.sh purge [options] <specifier>"},
		{args: []string{"purge", "https://esm.sh/react@19"}, err: "expected a package specifier"},
		{args: []string{"whoami", "extra"}, err: "Usage: esm.sh whoami"},
		{args: []string{"whoami"}, err: "run esm.sh login first"},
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
			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 || !strings.Contains(stderr.String(), tc.err) {
				t.Fatalf("expected exit 1 and %q on stderr, got %v: %s", tc.err, err, &stderr)
			}
		})
	}
}

func TestCommandHelp(t *testing.T) {
	for command, want := range map[string]string{
		"init": initHelpMessage, "add": addHelpMessage, "tidy": tidyHelpMessage, "config": configHelpMessage,
		"serve": serveHelpMessage, "login": loginHelpMessage, "whoami": whoamiHelpMessage, "purge": purgeHelpMessage,
		"deploy": deployHelpMessage, "version": versionHelpMessage,
	} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			for _, arg := range []string{"--help", "-h"} {
				cmd := exec.Command(os.Args[0], "-test.run=^TestCommandExitStatus$", "--", command, arg)
				cmd.Env = append(os.Environ(), "ESM_CLI_COMMAND_TEST=1")
				var stderr bytes.Buffer
				cmd.Stderr = &stderr
				out, err := cmd.Output()
				if err != nil || string(out) != want || stderr.Len() != 0 {
					t.Errorf("%s %s: err=%v stdout=%q stderr=%q", command, arg, err, out, stderr.String())
				}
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

func TestInitTemplates(t *testing.T) {
	for _, framework := range []string{"vanilla", "react", "preact", "vue", "svelte"} {
		for _, style := range []string{"vanilla", "tailwindcss"} {
			for _, lang := range []string{"js", "ts"} {
				t.Run(framework+"/"+style+"/"+lang, func(t *testing.T) {
					t.Chdir(t.TempDir())
					args := []string{"--template=" + framework, "myapp"}
					if style == "tailwindcss" {
						args = append(args, "--tailwindcss")
					} else {
						args = append(args, "--tailwindcss=false")
					}
					if lang == "ts" {
						args = append(args, "--typescript")
					} else if framework == "vanilla" && style == "vanilla" {
						args = nil
					}
					if err := initCommand(args, io.Discard); err != nil {
						t.Fatal(err)
					}
					index, err := os.ReadFile("myapp/index.html")
					if err != nil {
						t.Fatal(err)
					}
					entry, css := "main."+lang, "style.css"
					if framework == "react" || framework == "preact" {
						entry += "x"
					}
					if style == "tailwindcss" {
						css = "tailwind.css"
					}
					for _, file := range []string{entry, css} {
						if _, err := os.Stat(filepath.Join("myapp", file)); err != nil || !bytes.Contains(index, []byte("./"+file)) {
							t.Errorf("missing starter file or HTML reference %q: %v", file, err)
						}
					}
					if framework != "vanilla" && !bytes.Contains(index, []byte("https://esm.sh/"+framework+"@")) {
						t.Errorf("missing %s import", framework)
					}
					if _, err := os.Stat("myapp/tsconfig.json"); (err == nil) != (lang == "ts") {
						t.Errorf("unexpected tsconfig.json for %s: %v", lang, err)
					}
					greetingFile := entry
					switch framework {
					case "vue", "svelte":
						greetingFile = "App." + framework
						if lang == "js" {
							w := httptest.NewRecorder()
							website.ServeFiles(w, httptest.NewRequest("GET", "/?rev=1", nil), map[string][]byte{"index.html": index}, 1, true, nil)
							if !strings.Contains(w.Body.String(), `"./App.`+framework+`?rev=1"`) {
								t.Errorf("saved website does not pin its %s component", framework)
							}
						}
					case "react", "preact":
						greetingFile = "App." + lang + "x"
						main, err := os.ReadFile(filepath.Join("myapp", entry))
						if err != nil || !bytes.Contains(main, []byte(`"./App.`+lang+`x"`)) {
							t.Errorf("unexpected %s component import: %v", framework, err)
						}
					}
					app, err := os.ReadFile(filepath.Join("myapp", greetingFile))
					if err != nil || !bytes.Contains(app, []byte(">Hello world!</h1>")) {
						t.Errorf("missing greeting in %s: %v", greetingFile, err)
					}
				})
			}
		}
	}
}
