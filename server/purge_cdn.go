package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ije/gox/log"
)

var cloudflareAPIBaseURL = "https://api.cloudflare.com"

// purgeHTTPClient is a short-timeout client for the OAuth and CDN APIs, kept
// separate from the module-fetch client.
var purgeHTTPClient = &http.Client{Timeout: 15 * time.Second}

// purgeCloudflareCache evicts all URL variants under the package's normal and
// external-all prefixes, even when its origin artifacts have already been removed.
// Failures are logged but never fail the origin purge.
func purgeCloudflareCache(logger *log.Logger, origin string, pkgId string) {
	if origin == "" {
		return
	}
	origin = strings.TrimPrefix(strings.TrimPrefix(origin, "https://"), "http://")
	purgeCloudflare(logger, "prefixes", []string{origin + "/" + pkgId, origin + "/*" + pkgId})
}

func purgeCloudflare(logger *log.Logger, kind string, values []string) bool {
	if config.CloudflareZoneID == "" || config.CloudflareAPIToken == "" {
		return true
	}
	body, _ := json.Marshal(map[string][]string{kind: values})
	endpoint := cloudflareAPIBaseURL + "/client/v4/zones/" + config.CloudflareZoneID + "/purge_cache"
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		logger.Errorf("cloudflare purge: %v", err)
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+config.CloudflareAPIToken)
	res, err := purgeHTTPClient.Do(req)
	if err != nil {
		logger.Errorf("cloudflare purge: %v", err)
		return false
	}
	resBody, err := io.ReadAll(io.LimitReader(res.Body, MB))
	res.Body.Close()
	if err != nil {
		logger.Errorf("cloudflare purge: %v", err)
		return false
	}
	var result struct {
		Success bool `json:"success"`
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 || json.Unmarshal(resBody, &result) != nil || !result.Success {
		logger.Errorf("cloudflare purge: %s: %s", res.Status, strings.TrimSpace(string(resBody)))
		return false
	}
	logger.Debugf("cloudflare purge: evicted %v", values)
	return true
}
