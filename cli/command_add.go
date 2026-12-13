package cli

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/esm-dev/esm.sh/internal/importmap"
	"github.com/ije/gox/term"
	"golang.org/x/net/html"
	terminal "golang.org/x/term"
)

const addHelpMessage = `Add imports to the "importmap" in index.html

Usage: esm.sh add [options] [...imports]

Examples:
  esm.sh add react             ` + "\033[30m # use latest \033[0m" + `
  esm.sh add react@19          ` + "\033[30m # use semver range \033[0m" + `
  esm.sh add react@19.0.0      ` + "\033[30m # use exact version \033[0m" + `
  esm.sh add react/jsx-runtime ` + "\033[30m # specify a sub-module \033[0m" + `
  esm.sh add --all react       ` + "\033[30m # include all sub-modules of the import\033[0m" + `
  esm.sh add -D react          ` + "\033[30m # download modules into vendor/\033[0m" + `

Arguments:
  ...imports     Imports to add

Options:
  --all, -a       Add all sub-modules of the import without prompt
  --download, -D  Download modules into vendor/
  --no-sri        No "integrity" attribute added
  --no-prompt     Add imports without prompt
  --help, -h      Show help message
`

const htmlTemplate = `<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="UTF-8">
  <meta name="viewport" content="width=device-width, initial-scale=1.0">
  <script type="importmap">
%s
  </script>
	<script type="module">
		import * as mod from "%s";
		console.log(mod);
	</script>
</head>
<body>
  <p>Build with <a href="https://esm.sh">esm.sh</a> 💚</p>
</body>
</html>
`

var (
	CR  = []byte{'\r'}
	EOL = []byte{'\n'}
)

// Add adds imports to "importmap" script
func Add() {
	all := flag.Bool("all", false, "add all modules of the import")
	a := flag.Bool("a", false, "add all modules of the import")
	var download bool
	flag.BoolVar(&download, "download", false, "download modules into vendor/")
	flag.BoolVar(&download, "D", false, "download modules into vendor/")
	noPrompt := flag.Bool("no-prompt", false, "add imports without prompt")
	noSRI := flag.Bool("no-sri", false, "do not generate SRI for the import")
	specifiers, help := parseCommandFlags(addHelpMessage)

	if help || len(specifiers) == 0 {
		fmt.Print(addHelpMessage)
		return
	}

	err := updateImportMap(specifiers, *all || *a, *noPrompt, *noSRI, download)
	if err != nil {
		fmt.Fprintln(os.Stderr, term.Red("✖︎"), "Failed to add imports: "+err.Error())
		os.Exit(1)
	}
}

func updateImportMap(specifiers []string, all bool, noPrompt bool, noSRI bool, download bool) (err error) {
	last := make(map[string]int, len(specifiers))
	for i, specifier := range specifiers {
		last[specifier] = i
	}
	imports := make([]importmap.Import, 0, len(last))
	var starter string
	for i, specifier := range specifiers {
		if last[specifier] != i {
			continue
		}
		imp, err := importmap.ParseSpecifier(specifier)
		if err != nil {
			return err
		}
		if specifier == specifiers[0] {
			starter = imp.Specifier(false)
		}
		imports = append(imports, imp)
	}
	indexHtml, exists, err := lookupClosestFile("index.html")
	if err != nil {
		return
	}
	var downloadDir string
	if download {
		downloadDir = filepath.Dir(indexHtml)
	}

	if exists {
		var f *os.File
		f, err = os.Open(indexHtml)
		if err != nil {
			return
		}
		defer f.Close()
		source, err := io.ReadAll(f)
		if err != nil {
			return err
		}
		tokenizer := html.NewTokenizer(bytes.NewReader(source))
		importMap := importmap.Blank()
		offset, insertAt, start, end := 0, -1, -1, -1
		for {
			token := tokenizer.Next()
			if token == html.ErrorToken {
				if tokenizer.Err() != io.EOF {
					return tokenizer.Err()
				}
				break
			}
			tokenStart := offset
			offset += len(tokenizer.Raw())
			if token == html.EndTagToken {
				tagName, _ := tokenizer.TagName()
				if string(tagName) == "head" && insertAt < 0 {
					insertAt = tokenStart
				}
			}
			if token == html.StartTagToken {
				tagName, moreAttr := tokenizer.TagName()
				if string(tagName) == "script" {
					if insertAt < 0 {
						insertAt = tokenStart
					}
					var typeAttr string
					for moreAttr {
						var key, val []byte
						key, val, moreAttr = tokenizer.TagAttr()
						if string(key) == "type" {
							typeAttr = string(val)
							break
						}
					}
					if strings.EqualFold(typeAttr, "importmap") {
						start, end = offset, offset
						if tokenizer.Next() == html.TextToken {
							end += len(tokenizer.Raw())
							importMapRaw := bytes.TrimSpace(tokenizer.Raw())
							if len(importMapRaw) > 0 {
								importMap, err = importmap.Parse(nil, importMapRaw)
								if err != nil {
									return fmt.Errorf("invalid importmap script: %w", err)
								}
							}
						}
						break
					}
				}
			}
		}
		if err := setImportMapDefaultCDN(importMap); err != nil {
			return err
		}
		if err := addImports(importMap, imports, all, noPrompt, noSRI, downloadDir); err != nil {
			return err
		}
		buf := bytes.NewBuffer(nil)
		if start >= 0 {
			buf.Write(source[:start])
			buf.WriteString("\n")
			buf.WriteString(importMap.FormatJSON(2))
			buf.WriteString("\n  ")
			buf.Write(source[end:])
		} else {
			if insertAt < 0 {
				insertAt = len(source)
			}
			buf.Write(source[:insertAt])
			buf.WriteString("  <script type=\"importmap\">\n")
			buf.WriteString(importMap.FormatJSON(2))
			buf.WriteString("\n  </script>\n")
			buf.Write(source[insertAt:])
		}
		fi, erro := f.Stat()
		f.Close()
		if erro != nil {
			return erro
		}
		return replaceFileAt(indexHtml, buf.Bytes(), fi.Mode().Perm())
	} else {
		importMap := importmap.Blank()
		if err := setImportMapDefaultCDN(importMap); err != nil {
			return err
		}
		if err := addImports(importMap, imports, all, noPrompt, noSRI, downloadDir); err != nil {
			return err
		}
		err = os.WriteFile(indexHtml, fmt.Appendf(nil, htmlTemplate, importMap.FormatJSON(2), starter), 0644)
		if err == nil {
			fmt.Println(term.Dim("Created index.html with importmap script."))
		}
	}
	return
}

func addImports(im *importmap.ImportMap, imports []importmap.Import, all bool, noPrompt bool, noSRI bool, downloadDir string) error {
	interactive := terminal.IsTerminal(int(os.Stdout.Fd()))
	if interactive {
		fmt.Println(term.Dim("Resolving imports..."))
	}
	fetch := func(batch []importmap.Import) ([]importmap.ImportMeta, error) {
		results := make([]importmap.ImportMeta, len(batch))
		errs := make([]error, len(batch))
		var wg sync.WaitGroup
		for i, imp := range batch {
			wg.Go(func() {
				results[i], errs[i] = im.FetchImportMeta(imp)
			})
		}
		wg.Wait()
		return results, errors.Join(errs...)
	}
	resolved, err := fetch(imports)
	if err != nil {
		return err
	}
	if all {
		var subModules []importmap.Import
		offsets := make([]int, len(resolved)+1)
		for i, imp := range resolved {
			for _, exportPath := range imp.Exports {
				if validateExportPath(exportPath) {
					sub := imp.Import
					sub.SubPath = exportPath[2:]
					subModules = append(subModules, sub)
				}
			}
			offsets[i+1] = len(subModules)
		}
		if len(subModules) > 0 {
			subs, err := fetch(subModules)
			if err != nil {
				return err
			}
			// Apply each package's exports before the next argument.
			ordered := make([]importmap.ImportMeta, 0, len(resolved)+len(subs))
			for i, imp := range resolved {
				ordered = append(ordered, imp)
				ordered = append(ordered, subs[offsets[i]:offsets[i+1]]...)
			}
			resolved = ordered
		}
	}

	var added, warnings []string
	for _, imp := range resolved {
		warns, errs := im.AddImport(imp, noSRI || downloadDir != "")
		if len(errs) > 0 {
			return errors.Join(errs...)
		}
		warnings = append(warnings, warns...)
		added = append(added, imp.Specifier(false))
	}
	if interactive && !noPrompt && !all {
		raw := newTermRaw()
		if raw.isTTY() {
			term.HideCursor()
			defer term.ShowCursor()
			for _, imp := range resolved {
				if imp.SubPath != "" || len(imp.Exports) == 0 {
					continue
				}
				var subModules []string
				for _, exportPath := range imp.Exports {
					if validateExportPath(exportPath) {
						subModules = append(subModules, exportPath[2:])
					}
				}
				ui := subModuleSelectUI{term: raw, im: im, mainImport: &imp, noSRI: noSRI || downloadDir != ""}
				ui.init(subModules)
				if len(subModules) > 0 && ui.termHeight >= 4 {
					ui.show()
					for i, state := range ui.state {
						if state == subModuleAdded {
							added = append(added, ui.toSpecifier(i, false))
						}
					}
				}
			}
		}
	}
	if downloadDir != "" {
		if err := downloadImports(im, downloadDir, noSRI); err != nil {
			return err
		}
	}
	slices.Sort(added)
	for _, specifier := range slices.Compact(added) {
		if value, ok := im.Imports.Get(specifier); ok {
			fmt.Println(term.Green("✔"), specifier, term.Dim("→"), term.Dim(value))
		}
	}
	for _, warning := range warnings {
		fmt.Fprintln(os.Stderr, term.Yellow("[warn]"), warning)
	}
	return nil
}

// subModuleState is the state of a row in the sub-module picker:
// idle -> loading -> added | failed, added -> idle (removed), failed -> loading (retry)
type subModuleState uint8

const (
	subModuleIdle subModuleState = iota
	subModuleAdded
	subModuleLoading
	subModuleFailed
)

type subModuleSelectUI struct {
	term         *termRaw
	im           *importmap.ImportMap
	mainImport   *importmap.ImportMeta
	noSRI        bool
	cursor       int
	subModules   []string
	state        []subModuleState
	spinnerIndex int
	mu           sync.Mutex
	spinnerTimer *time.Timer
	spinnerChars []string
	termHeight   int
}

func (ui *subModuleSelectUI) init(subModules []string) {
	ui.subModules = make([]string, len(subModules)+1)
	ui.subModules[0] = "."
	copy(ui.subModules[1:], subModules)
	ui.state = make([]subModuleState, len(ui.subModules))
	ui.state[0] = subModuleAdded
	ui.spinnerChars = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
	_, height, err := ui.term.GetSize()
	if err == nil {
		ui.termHeight = height
	}
}

func (ui *subModuleSelectUI) show() {
	ui.render(false)

	defer func() {
		ui.mu.Lock()
		ui.clearLines()
		if ui.spinnerTimer != nil {
			ui.spinnerTimer.Stop()
			ui.spinnerTimer = nil
		}
		ui.mu.Unlock()
	}()

	// the add goroutines and the spinner timer share the state and the terminal with the key loop
	add := func(i int) {
		specifier := ui.toSpecifier(i, true)
		ui.state[i] = subModuleLoading
		if ui.spinnerTimer == nil {
			ui.spinnerTimer = time.AfterFunc(200*time.Millisecond, ui.spin)
		}
		go func() {
			_, errors := ui.im.AddImportFromSpecifier(specifier, ui.noSRI)
			ui.mu.Lock()
			if len(errors) > 0 {
				ui.state[i] = subModuleFailed
			} else {
				ui.state[i] = subModuleAdded
			}
			ui.mu.Unlock()
		}()
	}

	for {
		key := ui.term.Next()
		ui.mu.Lock()
		switch key {
		case 3, 27: // Ctrl+C, Escape
			ui.clearLines()
			os.Stdout.WriteString(term.Dim("Aborted.\n"))
			term.ShowCursor()
			os.Exit(0)
		case 13: // Enter
			if !ui.isPending() {
				ui.mu.Unlock()
				return
			}
		case 32: // Space
			switch ui.state[ui.cursor] {
			case subModuleIdle, subModuleFailed:
				add(ui.cursor)
			case subModuleAdded:
				// remove
				ui.im.Imports.Delete(ui.toSpecifier(ui.cursor, false))
				ui.state[ui.cursor] = subModuleIdle
			}
			ui.render(true)
		case 'a':
			for i, state := range ui.state {
				if state == subModuleIdle || state == subModuleFailed {
					add(i)
				}
			}
			ui.render(true)
		case 65, 16, 'p': // Up, ctrl+p, p
			if ui.cursor > 0 {
				ui.cursor--
				ui.render(true)
			}
		case 66, 14, 'n': // Down, ctrl+n, n
			if ui.cursor < len(ui.subModules)-1 {
				ui.cursor++
				ui.render(true)
			}
		}
		ui.mu.Unlock()
	}
}

// spin redraws the list while imports are loading.
func (ui *subModuleSelectUI) spin() {
	ui.mu.Lock()
	defer ui.mu.Unlock()
	if ui.spinnerTimer == nil {
		return
	}
	ui.spinnerIndex = (ui.spinnerIndex + 1) % len(ui.spinnerChars)
	ui.render(true)
	if ui.isPending() {
		ui.spinnerTimer.Reset(200 * time.Millisecond)
	} else {
		ui.spinnerTimer = nil
	}
}

func (ui *subModuleSelectUI) isPending() bool {
	return slices.Contains(ui.state, subModuleLoading)
}

func (ui *subModuleSelectUI) clearLines() {
	height := ui.maxLines() + 1
	term.MoveCursorUp(height)
	for range height {
		term.ClearLine()
		os.Stdout.Write(EOL) // move to the next line
	}
	term.ClearLine()
	term.MoveCursorUp(height)
}

func (ui *subModuleSelectUI) maxLines() int {
	return min(ui.termHeight-3, len(ui.subModules))
}

func (ui *subModuleSelectUI) render(resetCursor bool) {
	start := 0
	maxLines := ui.maxLines()
	if ui.cursor >= maxLines {
		start = ui.cursor - maxLines + 1
	}
	if start+maxLines > len(ui.subModules) {
		start = max(len(ui.subModules)-maxLines, 0)
	}
	end := min(start+maxLines, len(ui.subModules))
	visibleLines := ui.subModules[start:end]
	stdout := os.Stdout

	if resetCursor {
		term.MoveCursorUp(len(visibleLines) + 1)
	}
	stdout.Write(CR)
	stdout.WriteString(term.Cyan("Select sub-modules of " + term.Underline(ui.mainImport.Specifier(true))))
	stdout.Write(EOL)
	for i := range visibleLines {
		index := start + i
		state := ui.state[index]
		stdout.Write(CR)
		term.ClearLineRight()
		switch state {
		case subModuleIdle:
			if index == ui.cursor {
				stdout.WriteString("○")
			} else {
				stdout.WriteString(term.Dim("○"))
			}
		case subModuleAdded:
			stdout.WriteString(term.Green("✔"))
		case subModuleLoading:
			stdout.WriteString(term.Dim(ui.spinnerChars[ui.spinnerIndex]))
		case subModuleFailed:
			stdout.WriteString(term.Red("✖︎"))
		}
		stdout.Write([]byte{' '})
		specifier := ui.toSpecifier(index, false)
		if index == ui.cursor {
			stdout.WriteString(specifier)
		} else {
			stdout.WriteString(term.Dim(specifier))
		}
		stdout.Write(EOL)
	}

	stdout.Write(CR)
	stdout.WriteString("[a]")
	stdout.WriteString(term.Dim(" add all "))
	stdout.WriteString("[space]")
	stdout.WriteString(term.Dim(" add/remove "))
	stdout.WriteString("[enter]")
	stdout.WriteString(term.Dim(" confirm"))
}

func (ui *subModuleSelectUI) toSpecifier(subModuleIndex int, withVersion bool) string {
	subModule := ui.subModules[subModuleIndex]
	if subModule == "." {
		return ui.mainImport.Specifier(withVersion)
	}
	return ui.mainImport.Specifier(withVersion) + "/" + subModule
}

func validateExportPath(exportPath string) bool {
	return strings.HasPrefix(exportPath, "./") && !strings.HasSuffix(exportPath, ".css") && !strings.HasSuffix(exportPath, ".json") && !strings.ContainsRune(exportPath, '*')
}
