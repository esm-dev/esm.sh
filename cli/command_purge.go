package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

const purgeHelpMessage = `Purge cached package builds or refresh version resolution

Usage: esm.sh purge [options] <package|url>

Examples:
  esm.sh purge react@19.0.0
  esm.sh purge https://esm.sh/react@19

Arguments:
  package|url  Package specifier or esm.sh URL to purge

Options:
  --help, -h   Show help message
`

func purgeCommand() error {
	args, help := parseCommandFlags(purgeHelpMessage)
	if help {
		fmt.Print(purgeHelpMessage)
		return nil
	}
	if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
		return errors.New(strings.TrimSpace(purgeHelpMessage))
	}
	api, err := authenticatedAPI()
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]string{"url": args[0]})
	if err != nil {
		return err
	}
	var out struct {
		Package, Version string
		ResolutionOnly   bool
	}
	if err := api.post("purge", bytes.NewReader(body), "application/json", http.StatusOK, &out); err != nil {
		return err
	}
	if out.ResolutionOnly {
		fmt.Printf("Refreshed version resolution for %s@%s\n", out.Package, out.Version)
	} else {
		fmt.Printf("Purged %s@%s\n", out.Package, out.Version)
	}
	return nil
}
