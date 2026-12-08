package cli

import (
	"bufio"
	"crypto/rand"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/term"
)

// termRaw implements term.Raw.
type termRaw struct {
	fd    int
	input *bufio.Reader
}

func newTermRaw() *termRaw {
	return &termRaw{
		fd:    int(os.Stdin.Fd()),
		input: bufio.NewReader(os.Stdin),
	}
}

func (t *termRaw) Next() byte {
	if t.input.Buffered() == 0 {
		oldState, err := term.MakeRaw(t.fd)
		if err != nil {
			panic(err)
		}
		defer term.Restore(t.fd, oldState)
	}
	key, err := t.input.ReadByte()
	if err != nil {
		panic(err)
	}
	if key == '\x1b' && t.input.Buffered() >= 2 {
		seq, _ := t.input.Peek(2)
		if seq[0] == '[' || seq[0] == 'O' {
			key = seq[1]
			t.input.Discard(2)
		}
	}
	if key == '\n' {
		return '\r'
	}
	return key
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
	// [warning] the flag package stops at the first argument, parse again to accept flags after it
	for rest := os.Args[2:]; ; {
		flag.CommandLine.Parse(rest)
		if flag.NArg() == 0 {
			break
		}
		args, rest = append(args, flag.Arg(0)), flag.Args()[1:]
	}
	return args, *help || *h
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
	if err == nil {
		// [warning] the create mode is masked by umask, set it again to keep the original mode.
		err = f.Chmod(mode)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return root.Rename(tmp, name)
}

// [warning] replace the symlink target, a rename on the link itself would turn it into a regular file.
func replaceFileAt(filename string, data []byte, mode fs.FileMode) error {
	real, err := filepath.EvalSymlinks(filename)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(filepath.Dir(real))
	if err != nil {
		return err
	}
	defer root.Close()
	return replaceFile(root, filepath.Base(real), data, mode)
}
