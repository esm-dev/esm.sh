package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var apiHTTPClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type apiClient struct {
	origin string
	token  string
}

func apiOrigin(origin string) (string, error) {
	if origin == "" {
		var err error
		origin, err = configuredCDNOrigin()
		if err != nil {
			return "", err
		}
	} else if origin = normalizeOrigin(origin); origin == "" {
		return "", errors.New("ESM_SH_ORIGIN must be a URL origin with a domain name")
	}
	if strings.HasPrefix(origin, "http://") {
		u, _ := url.Parse(origin)
		if !strings.EqualFold(u.Hostname(), "localhost") {
			return "", errors.New("GitHub login tokens require HTTPS or HTTP on localhost")
		}
	}
	return origin, nil
}

func authenticatedAPI(originOverride string) (apiClient, error) {
	origin, err := apiOrigin(originOverride)
	if err != nil {
		return apiClient{}, err
	}
	token, err := authToken(origin, "")
	return apiClient{origin: origin, token: token}, err
}

func (api apiClient) post(command string, body io.Reader, contentType string, wantStatus int, result any) error {
	return api.request(http.MethodPost, command, body, contentType, wantStatus, result)
}

func (api apiClient) request(method, command string, body io.Reader, contentType string, wantStatus int, result any) error {
	// [warning] uploading a deploy archive may take minutes on a slow link, the server reads it for up to five.
	timeout := 2 * time.Minute
	if body != nil {
		timeout = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, api.origin+"/"+command, body)
	if err != nil {
		return err
	}
	if api.token != "" {
		req.Header.Set("Authorization", "Bearer "+api.token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	res, err := apiHTTPClient.Do(req)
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
