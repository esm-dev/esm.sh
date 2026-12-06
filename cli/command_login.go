package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"golang.org/x/term"
)

const loginHelpMessage = `Sign in with GitHub to deploy websites and purge packages

Usage: esm.sh login [options]

Options:
  --help, -h  Show help message
`

func loginCommand() error {
	args, help := parseCommandFlags(loginHelpMessage)
	if help {
		fmt.Print(loginHelpMessage)
		return nil
	}
	if len(args) != 0 {
		return errors.New(strings.TrimSpace(loginHelpMessage))
	}
	origin, err := apiOrigin()
	if err != nil {
		return err
	}
	fmt.Printf("Open %s/auth and sign in with GitHub.\nPaste the session token: ", origin)
	var token []byte
	if term.IsTerminal(int(os.Stdin.Fd())) {
		token, err = term.ReadPassword(int(os.Stdin.Fd()))
	} else {
		token, err = bufio.NewReader(io.LimitReader(os.Stdin, 4096)).ReadBytes('\n')
		if err == io.EOF {
			err = nil
		}
	}
	fmt.Println()
	if err != nil {
		return err
	}
	api := apiClient{origin: origin, token: string(bytes.TrimSpace(token))}
	res, err := api.request(http.MethodGet, "auth", nil, "")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	var user struct{ Login string }
	if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&user) != nil || user.Login == "" {
		return errors.New("invalid or expired login")
	}
	if _, err := authToken(origin, api.token); err != nil {
		return err
	}
	fmt.Println("Signed in as " + user.Login)
	return nil
}
