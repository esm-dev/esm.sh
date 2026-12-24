package cli

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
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
	api := apiClient{origin: origin}
	var attempt struct{ ID, Secret, Code string }
	if err := api.post("_auth/cli", nil, "", http.StatusCreated, &attempt); err != nil {
		return err
	}
	if attempt.ID == "" || attempt.Secret == "" || attempt.Code == "" {
		return errors.New("invalid login response")
	}
	code := url.QueryEscape(attempt.ID)
	fmt.Printf("Open %s/_auth/verify?code=%s, enter the code %s, and sign in with GitHub.\n", origin, code, attempt.Code)
	api.token = attempt.Secret
	for deadline := time.Now().Add(10 * time.Minute); time.Now().Before(deadline); time.Sleep(2 * time.Second) {
		var result struct {
			Pending      bool
			Login, Token string
		}
		if err := api.post("_auth/cli?code="+code, nil, "", http.StatusOK, &result); err != nil {
			return err
		}
		if result.Pending {
			continue
		}
		if result.Login == "" || result.Token == "" {
			return errors.New("invalid login response")
		}
		if _, err := authToken(origin, result.Token); err != nil {
			return err
		}
		fmt.Println("Signed in as " + result.Login)
		return nil
	}
	return errors.New("login expired, run esm.sh login again")
}
