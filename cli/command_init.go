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

const initHelpMessage = `Create a no-build website

Usage: esm.sh init [options] [app-name]

Pass --template to skip all prompts and use defaults for omitted options.

Examples:
  esm.sh init
  esm.sh init blog --template preact --tailwindcss --typescript

Arguments:
  app-name                Name of the project directory (default: myapp)

Options:
  --template <framework>  Choose vanilla, react, preact, vue, or svelte (default: vanilla)
  --tailwindcss           Use Tailwind CSS. Pass --tailwindcss=false for plain CSS (default)
  --typescript            Use TypeScript. Pass --typescript=false for JavaScript (default)
  --help, -h              Show help message
`

//go:embed templates
var initTemplates embed.FS

func initCommand(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("init", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	framework := flags.String("template", "vanilla", "website framework")
	tailwind := flags.Bool("tailwindcss", false, "use Tailwind CSS")
	typescript := flags.Bool("typescript", false, "generate TypeScript source")
	name := "myapp"
	hasName := false
	for {
		if err := flags.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				fmt.Fprint(out, initHelpMessage)
				return nil
			}
			return fmt.Errorf("%w\n\n%s", err, strings.TrimSpace(initHelpMessage))
		}
		if flags.NArg() == 0 {
			break
		}
		if hasName {
			return errors.New(strings.TrimSpace(initHelpMessage))
		}
		name, args = flags.Arg(0), flags.Args()[1:]
		hasName = true
	}
	frameworks := []string{"Vanilla", "React", "Preact", "Vue", "Svelte"}
	if !slices.ContainsFunc(frameworks, func(label string) bool { return strings.ToLower(label) == *framework }) {
		return fmt.Errorf("unknown template %q (choose %s)", *framework, strings.ToLower(strings.Join(frameworks, ", ")))
	}
	raw := newTermRaw()
	interactive := raw.isTTY() && out == os.Stdout && terminal.IsTerminal(int(os.Stdout.Fd()))
	set := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { set[f.Name] = true })
	prompt := interactive && !set["template"]
	if prompt && !hasName {
		fmt.Fprintf(out, "%sProject name: %s ", term.Cyan("? "), term.Dim("("+name+")"))
		line, err := raw.input.ReadString('\n')
		if err != nil {
			return err
		}
		if input := strings.TrimRight(line, "\r\n"); input != "" {
			name = input
		}
		term.MoveCursorUp(1)
		term.ClearLine()
		fmt.Fprintln(out, term.Green("✔ ")+"Project name:", term.Dim(name))
	}
	if !filepath.IsLocal(name) || filepath.Base(name) != name || name == "." || strings.HasPrefix(name, "-") {
		return fmt.Errorf("expected an app name, got %q", name)
	}
	if _, err := os.Lstat(name); err == nil {
		return &os.PathError{Op: "mkdir", Path: name, Err: fs.ErrExist}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if prompt {
		*framework = strings.ToLower(term.Select(raw, "Select a framework:", frameworks))
		if !set["tailwindcss"] {
			*tailwind = term.Select(raw, "Select a CSS framework:", []string{"Vanilla", "Tailwind"}) == "Tailwind"
		}
		if !set["typescript"] {
			*typescript = term.Select(raw, "Select a variant:", []string{"JavaScript", "TypeScript"}) == "TypeScript"
		}
	}

	dir := "templates/"
	if *tailwind {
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
	js := strings.NewReplacer(`.tsx"`, `.jsx"`, `.ts"`, `.js"`, ` lang="ts"`, "", ")!", ")")
	err = fs.WalkDir(src, ".", func(file string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return os.Mkdir(filepath.Join(project, file), 0755)
		}
		data, err := fs.ReadFile(src, file)
		if err != nil {
			return err
		}
		if !*typescript {
			switch filepath.Ext(file) {
			case ".ts", ".tsx", ".html", ".vue", ".svelte":
				file = strings.ReplaceAll(file, ".ts", ".js")
				data = []byte(js.Replace(string(data)))
			}
		}
		if file == "index.html" {
			data = bytes.Replace(data, []byte("{{appName}}"), []byte(html.EscapeString(name)), 1)
		}
		return os.WriteFile(filepath.Join(project, file), data, 0644)
	})
	if err != nil {
		return err
	}
	if *typescript {
		jsx := ""
		if *framework == "react" || *framework == "preact" {
			jsx = `,
    "jsx": "react-jsx",
    "jsxImportSource": "` + *framework + `"`
		}
		tsconfig := `{
  "compilerOptions": {
    "target": "ESNext",
    "module": "Preserve",
    "allowImportingTsExtensions": true,
    "noEmit": true` + jsx + `
  }
}
`
		if err := os.WriteFile(filepath.Join(project, "tsconfig.json"), []byte(tsconfig), 0644); err != nil {
			return err
		}
	}
	if err := os.Rename(project, name); err != nil {
		return err
	}
	if interactive {
		cmd := "esm.sh"
		if strings.Contains(filepath.ToSlash(os.Args[0]), "/node_modules/") {
			cmd = "npx esm.sh"
		}
		fmt.Fprintln(out, "\n"+term.Green("✔ ")+"Project created.")
		fmt.Fprintf(out, "\nFrom %s, run\n\n  %s serve --dev\n", term.Bold(name), cmd)
	} else {
		fmt.Fprintln(out, "Created", filepath.Join(name, "index.html"))
	}
	return nil
}
