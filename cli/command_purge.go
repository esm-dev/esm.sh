package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/esm-dev/esm.sh/internal/importmap"
)

const purgeHelpMessage = `Purge cached package builds or refresh version resolution

Usage: esm.sh purge [options] <specifier>

Examples:
  esm.sh purge react@19.0.0
  esm.sh purge react@19

Arguments:
  specifier   Package to purge on the configured CDN (or $ESM_SH_ORIGIN)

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
	specifier := strings.TrimSpace(args[0])
	if _, err := importmap.SpecifierPath(specifier); err != nil {
		return err
	}
	api, err := authenticatedAPI(os.Getenv("ESM_SH_ORIGIN"))
	// [warning] servers without GitHub OAuth accept purges without a token.
	if err != nil && !errors.Is(err, errNotLoggedIn) {
		return err
	}
	body, err := json.Marshal(map[string]string{"specifier": specifier})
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
