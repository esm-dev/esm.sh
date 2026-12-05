package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

var apiHTTPClient = &http.Client{
	Timeout:       2 * time.Minute,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type apiClient struct {
	origin string
	token  string
}

func apiOrigin() (string, error) {
	var origin string
	if override := os.Getenv("ESM_SH_ORIGIN"); override != "" {
		origin = normalizeOrigin(override)
		if origin == "" {
			return "", errors.New("ESM_SH_ORIGIN must be a valid URL origin")
		}
	} else {
		var err error
		origin, err = configuredCDNOrigin()
		if err != nil {
			return "", err
		}
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme == "http" && !strings.EqualFold(u.Hostname(), "localhost") && !net.ParseIP(u.Hostname()).IsLoopback() {
		return "", errors.New("GitHub login tokens require HTTPS or a loopback HTTP origin")
	}
	return origin, nil
}

func authenticatedAPI() (apiClient, error) {
	origin, err := apiOrigin()
	if err != nil {
		return apiClient{}, err
	}
	token, err := authToken(origin, "")
	return apiClient{origin: origin, token: token}, err
}

func (api apiClient) request(method, command string, body io.Reader, contentType string) (*http.Response, error) {
	req, err := http.NewRequest(method, api.origin+"/"+command, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+api.token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return apiHTTPClient.Do(req)
}

func (api apiClient) post(command string, body io.Reader, contentType string, wantStatus int, result any) error {
	res, err := api.request(http.MethodPost, command, body, contentType)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != wantStatus {
		var failure struct{ Message string }
		json.NewDecoder(io.LimitReader(res.Body, 65536)).Decode(&failure)
		return fmt.Errorf("%s: %s %s", command, res.Status, failure.Message)
	}
	return json.NewDecoder(res.Body).Decode(result)
}
