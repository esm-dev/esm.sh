package cli

import (
	"errors"
	"fmt"
	"html"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const initUsage = "Usage: esm.sh init [app-name]"

const starterHTML = `<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>%[1]s</title>
  <script type="importmap">
    { "imports": {} }
  </script>
</head>
<body>
  <h1>%[1]s</h1>
</body>
</html>
`

func initCommand(args []string, out io.Writer) error {
	name := "myapp"
	switch len(args) {
	case 0:
	case 1:
		name = args[0]
		if name == "-h" || name == "--help" {
			fmt.Fprintln(out, initUsage)
			return nil
		}
		if !filepath.IsLocal(name) || filepath.Base(name) != name || name == "." || strings.HasPrefix(name, "-") {
			return fmt.Errorf("expected an app name, got %q", name)
		}
	default:
		return errors.New(initUsage)
	}
	if err := os.Mkdir(name, 0755); err != nil {
		return err
	}
	root, err := os.OpenRoot(name)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := replaceFile(root, "index.html", fmt.Appendf(nil, starterHTML, html.EscapeString(name)), 0644); err != nil {
		os.Remove(name)
		return err
	}
	fmt.Fprintln(out, "Created", filepath.Join(name, "index.html"))
	return nil
}
