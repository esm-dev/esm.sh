package cli

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/esm-dev/esm.sh/internal/importmap"
	"github.com/ije/gox/set"
	"github.com/ije/gox/term"
	"golang.org/x/net/html"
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

	err := updateImportMap(set.New(specifiers...).Values(), *all || *a, *noPrompt, *noSRI, download)
	if err != nil {
		fmt.Fprintln(os.Stderr, term.Red("✖︎"), "Failed to add imports: "+err.Error())
		os.Exit(1)
	}
}

func updateImportMap(specifiers []string, all bool, noPrompt bool, noSRI bool, download bool) (err error) {
	imports := make([]importmap.Import, len(specifiers))
	for i, specifier := range specifiers {
		imports[i], err = importmap.ParseSpecifier(specifier)
		if err != nil {
			return
		}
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
		if !addImports(importMap, imports, all, noPrompt, noSRI, downloadDir) {
			return fmt.Errorf("could not resolve imports")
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
		if !addImports(importMap, imports, all, noPrompt, noSRI, downloadDir) {
			return fmt.Errorf("could not resolve imports")
		}
		err = os.WriteFile(indexHtml, fmt.Appendf(nil, htmlTemplate, importMap.FormatJSON(2), imports[0].Specifier(false)), 0644)
		if err == nil {
			fmt.Println(term.Dim("Created index.html with importmap script."))
		}
	}
	return
}

func addImports(im *importmap.ImportMap, imports []importmap.Import, all bool, noPrompt bool, noSRI bool, downloadDir string) bool {
	term.HideCursor()
	defer term.ShowCursor()

	startTime := time.Now()
	spinner := term.NewSpinner(term.SpinnerConfig{})
	spinner.Start()

	// stop spinner and print errors
	onErrors := func(errors []error) {
		spinner.Stop()
		for _, err := range errors {
			fmt.Println(term.Red("[error]"), err.Error())
		}
	}

	var resolvedImports []importmap.ImportMeta
	var addedSpecifiers []string
	var warnings []string
	var errors []error
	var lock sync.Mutex
	var wg sync.WaitGroup
	for _, imp := range imports {
		wg.Go(func() {
			imp, err := im.FetchImportMeta(imp)
			lock.Lock()
			defer lock.Unlock()
			if err != nil {
				errors = append(errors, err)
				return
			}
			resolvedImports = append(resolvedImports, imp)
		})
	}
	wg.Wait()

	if len(errors) > 0 {
		onErrors(errors)
		return false
	}

	if all {
		var wg sync.WaitGroup
		for _, imp := range resolvedImports {
			if len(imp.Exports) > 0 {
				for _, exportPath := range imp.Exports {
					if validateExportPath(exportPath) {
						wg.Go(func() {
							meta, err := im.FetchImportMeta(importmap.Import{
								Name:    imp.Name,
								Version: imp.Version,
								SubPath: exportPath[2:],
								Github:  imp.Github,
								Jsr:     imp.Jsr,
								Dev:     imp.Dev,
							})
							lock.Lock()
							defer lock.Unlock()
							if err != nil {
								errors = append(errors, err)
								return
							}
							resolvedImports = append(resolvedImports, meta)
						})
					}
				}
			}
		}
		wg.Wait()
		if len(errors) > 0 {
			onErrors(errors)
			return false
		}
	}

	for _, imp := range resolvedImports {
		warns, errors := im.AddImport(imp, noSRI || downloadDir != "")
		if len(errors) > 0 {
			onErrors(errors)
			return false
		}
		warnings = append(warnings, warns...)
		addedSpecifiers = append(addedSpecifiers, imp.Specifier(false))
	}

	spinner.Stop()

	if !noPrompt && !all {
		term := newTermRaw()
		if term.isTTY() {
			for _, imp := range resolvedImports {
				if imp.SubPath == "" && len(imp.Exports) > 0 {
					var subModules = make([]string, 0, len(imp.Exports)+1)
					for _, exportPath := range imp.Exports {
						if validateExportPath(exportPath) {
							subModules = append(subModules, exportPath[2:])
						}
					}
					if len(subModules) > 0 {
						ui := &subModuleSelectUI{term: term, im: im, mainImport: &imp, noSRI: noSRI || downloadDir != ""}
						ui.init(subModules)
						if ui.termHeight >= 4 {
							ui.show()
							addedSpecifiers = []string{}
							for i := range ui.subModules {
								if ui.state[i] == 1 {
									addedSpecifiers = append(addedSpecifiers, ui.toSpecifier(i, false))
								}
							}
						}
					}
				}
			}
		}
	}

	if downloadDir != "" {
		spinner.Start()
		if err := downloadImports(im, downloadDir, noSRI); err != nil {
			onErrors([]error{err})
			return false
		}
		spinner.Stop()
	}

	sort.Strings(addedSpecifiers)
	for _, specifier := range addedSpecifiers {
		if value, ok := im.Imports.Get(specifier); ok {
			fmt.Println(term.Green("✔"), specifier, term.Dim("→"), term.Dim(value))
		}
	}

	if len(warnings) > 0 {
		for _, warning := range warnings {
			fmt.Println(term.Yellow("[warn]"), warning)
		}
	}

	fmt.Println(term.Green("✦"), "Done in", term.Dim(time.Since(startTime).String()))
	return true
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

	// [warning] the add goroutines and the spinner timer share the state and the terminal with the key loop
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
