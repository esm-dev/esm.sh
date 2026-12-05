package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

func purgeCommand() error {
	const usage = "Usage: esm.sh purge <package|url>"
	args, help := parseCommandFlags()
	if help {
		fmt.Println(usage)
		return nil
	}
	if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
		return errors.New(usage)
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
