package cli

import (
	"crypto/rand"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/term"
)

// termRaw implements the `term.Raw“ interface of github.com/ije/gox
type termRaw struct {
	fd int
}

func newTermRaw() *termRaw {
	return &termRaw{
		fd: int(os.Stdin.Fd()),
	}
}

func (t *termRaw) Next() byte {
	oldState, err := term.MakeRaw(t.fd)
	if err != nil {
		panic(err)
	}
	defer term.Restore(t.fd, oldState)

	buf := make([]byte, 3)
	n, err := os.Stdin.Read(buf)
	if err != nil {
		panic(err)
	}

	// The third byte is the key specific value we are looking for.
	// See: https://en.wikipedia.org/wiki/ANSI_escape_code
	if n == 3 {
		return buf[2]
	}

	return buf[0]
}

func (t *termRaw) GetSize() (width int, height int, err error) {
	return term.GetSize(t.fd)
}

func (t *termRaw) isTTY() bool {
	return term.IsTerminal(t.fd)
}

// parseCommandFlags parses the command flags
func parseCommandFlags(helpMessage string) (args []string, helpFlag bool) {
	flag.CommandLine.Usage = func() { fmt.Fprint(flag.CommandLine.Output(), helpMessage) }
	help := flag.Bool("help", false, "Print help message")
	h := flag.Bool("h", false, "Print help message")
	flag.CommandLine.Parse(os.Args[2:])
	return flag.CommandLine.Args(), *help || *h
}

func lookupClosestFile(name string) (filename string, exists bool, err error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", false, err
	}
	dir := cwd
	for {
		indexHtml := filepath.Join(dir, name)
		fi, err := os.Stat(indexHtml)
		if err == nil && !fi.IsDir() {
			return indexHtml, true, nil
		}
		if err != nil && !os.IsNotExist(err) {
			return "", false, err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return filepath.Join(cwd, name), false, nil
}

func replaceFile(root *os.Root, name string, data []byte, mode fs.FileMode) error {
	tmp := ".esm-" + rand.Text()
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	_, err = f.Write(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return root.Rename(tmp, name)
}
