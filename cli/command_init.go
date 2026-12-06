package cli

import (
	"bytes"
	"embed"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ije/gox/term"
	terminal "golang.org/x/term"
)

const initUsage = "Usage: esm.sh init [app-name] [--template vanilla|react|vue|svelte] [--style vanilla|tailwindcss]"

//go:embed templates
var initTemplates embed.FS

func initCommand(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("init", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	framework := flags.String("template", "vanilla", "website framework")
	style := flags.String("style", "vanilla", "stylesheet")
	var name string
	for {
		if err := flags.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				fmt.Fprintln(out, initUsage)
				return nil
			}
			return err
		}
		if flags.NArg() == 0 {
			break
		}
		if name != "" {
			return errors.New(initUsage)
		}
		name, args = flags.Arg(0), flags.Args()[1:]
		if !filepath.IsLocal(name) || filepath.Base(name) != name || name == "." || strings.HasPrefix(name, "-") {
			return fmt.Errorf("expected an app name, got %q", name)
		}
	}
	if name == "" {
		name = "myapp"
	}
	frameworks := []string{"vanilla", "react", "vue", "svelte"}
	styles := []string{"vanilla", "tailwindcss"}
	if !slices.Contains(frameworks, *framework) {
		return fmt.Errorf("unknown template %q (choose %s)", *framework, strings.Join(frameworks, ", "))
	}
	if *style == "tailwind" {
		*style = "tailwindcss"
	}
	if !slices.Contains(styles, *style) {
		return fmt.Errorf("unknown style %q (choose %s)", *style, strings.Join(styles, ", "))
	}
	if _, err := os.Lstat(name); err == nil {
		return &os.PathError{Op: "mkdir", Path: name, Err: fs.ErrExist}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if raw := newTermRaw(); raw.isTTY() && out == os.Stdout && terminal.IsTerminal(int(os.Stdout.Fd())) {
		set := map[string]bool{}
		flags.Visit(func(f *flag.Flag) { set[f.Name] = true })
		if !set["template"] {
			*framework = term.Select(raw, "Select a framework:", frameworks)
		}
		if !set["style"] {
			*style = term.Select(raw, "Select a style:", styles)
		}
	}

	dir := "templates/"
	if *style == "tailwindcss" {
		dir += "with-tailwindcss/"
	}
	src, err := fs.Sub(initTemplates, dir+*framework)
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(".", ".esm-init-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	project := filepath.Join(tmp, name)
	if err := os.CopyFS(project, src); err != nil {
		return err
	}
	index, err := fs.ReadFile(src, "index.html")
	if err != nil {
		return err
	}
	index = bytes.Replace(index, []byte("{{appName}}"), []byte(html.EscapeString(name)), 1)
	if err := os.WriteFile(filepath.Join(project, "index.html"), index, 0644); err != nil {
		return err
	}
	if err := os.Rename(project, name); err != nil {
		return err
	}
	fmt.Fprintln(out, "Created", filepath.Join(name, "index.html"))
	return nil
}
