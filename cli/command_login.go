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

	"golang.org/x/term"
)

func loginCommand() error {
	const usage = "Usage: esm.sh login"
	args, help := parseCommandFlags()
	if help {
		fmt.Println(usage)
		return nil
	}
	if len(args) != 0 {
		return errors.New(usage)
	}
	origin, err := apiOrigin()
	if err != nil {
		return err
	}
	fmt.Printf("Open %s/login and sign in with GitHub.\nPaste the session token: ", origin)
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
	res, err := api.request(http.MethodGet, "login", nil, "")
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
