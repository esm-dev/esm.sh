package cli

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
)

const whoamiHelpMessage = `Show the signed-in GitHub username for the configured CDN

Usage: esm.sh whoami [options]

Options:
  --help, -h  Show help message
`

func whoamiCommand() error {
	args, help := parseCommandFlags(whoamiHelpMessage)
	if help {
		fmt.Print(whoamiHelpMessage)
		return nil
	}
	if len(args) != 0 {
		return errors.New(strings.TrimSpace(whoamiHelpMessage))
	}
	api, err := authenticatedAPI(os.Getenv("ESM_SH_ORIGIN"))
	if err != nil {
		return err
	}
	var user struct{ Login string }
	if err := api.request(http.MethodGet, "auth", nil, "", http.StatusOK, &user); err != nil {
		return err
	}
	if user.Login == "" {
		return errors.New("missing GitHub username in auth response")
	}
	fmt.Println(user.Login)
	return nil
}
