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

Examples:
  esm.sh serve
  esm.sh serve ./blog --port 4000

Arguments:
  directory      Website directory (default: current directory)

Options:
  --port <port>  Listen on this port (default: 3000)
  --help, -h     Show help message
`

func serveCommand(args []string) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	port := flags.Int("port", 3000, "local HTTP port")
	dir := "."
	hasDir := len(args) > 0 && !strings.HasPrefix(args[0], "-")
	if hasDir {
		dir, args = args[0], args[1:]
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Print(serveHelpMessage)
			return nil
		}
		return fmt.Errorf("%w\n\n%s", err, strings.TrimSpace(serveHelpMessage))
	}
	if flags.NArg() > 0 {
		if hasDir || flags.NArg() != 1 {
			return errors.New(strings.TrimSpace(serveHelpMessage))
		}
		dir = flags.Arg(0)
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
	return http.Serve(listener, web.NewHandler(web.Config{AppDir: dir}))
}
