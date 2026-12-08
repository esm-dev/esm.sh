package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/esm-dev/esm.sh/web"
)

const serveHelpMessage = `Serve a no-build website on localhost

Usage: esm.sh serve [options] [directory]

Compilers use system Bun or Node.js. If neither is installed, the CLI downloads Node.js.

Examples:
  esm.sh serve
  esm.sh serve ./blog --port 8080

Arguments:
  directory      Website directory (default: current directory)

Options:
  --dev, -D      Enable hot reload and source maps
  --port <port>  Listen on this port (default: 3000)
  --help, -h     Show help message
`

func serveCommand(args []string) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dev := flags.Bool("dev", false, "enable hot reload and source maps")
	flags.BoolVar(dev, "D", false, "alias for --dev")
	port := flags.Int("port", 3000, "local HTTP port")
	dir := "."
	hasDir := false
	for {
		if err := flags.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				fmt.Print(serveHelpMessage)
				return nil
			}
			return fmt.Errorf("%w\n\n%s", err, strings.TrimSpace(serveHelpMessage))
		}
		if flags.NArg() == 0 {
			break
		}
		if hasDir {
			return errors.New(strings.TrimSpace(serveHelpMessage))
		}
		dir, args = flags.Arg(0), flags.Args()[1:]
		hasDir = true
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	root.Close()
	listener, err := net.Listen("tcp", net.JoinHostPort("localhost", strconv.Itoa(*port)))
	if err != nil {
		return err
	}
	defer listener.Close()
	fmt.Printf("Serving %s at http://localhost:%d\n", dir, listener.Addr().(*net.TCPAddr).Port)
	cdn, err := configuredCDNOrigin()
	if err != nil {
		return err
	}
	return http.Serve(listener, web.NewHandler(web.Config{AppDir: dir, Dev: *dev, CDN: cdn}))
}
