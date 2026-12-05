package cli

import (
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/esm-dev/esm.sh/web"
)

func serveCommand(args []string) error {
	const usage = "Usage: esm.sh serve [directory] [--port 3000]"
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	port := flags.Int("port", 3000, "local HTTP port")
	flags.Usage = func() { fmt.Fprintln(flags.Output(), usage) }
	dir := "."
	hasDir := len(args) > 0 && !strings.HasPrefix(args[0], "-")
	if hasDir {
		dir, args = args[0], args[1:]
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() > 0 {
		if hasDir || flags.NArg() != 1 {
			return errors.New(usage)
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
