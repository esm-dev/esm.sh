package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/esm-dev/esm.sh/internal/importmap"
	"golang.org/x/net/idna"
)

var apiHTTPClient = &http.Client{
	Timeout:       2 * time.Minute,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type apiClient struct {
	origin string
	token  string
}

var originHost = idna.New(idna.MapForLookup(), idna.BidiRule(), idna.VerifyDNSLength(true))

func apiOrigin() (string, error) {
	value := os.Getenv("ESM_SH_ORIGIN")
	if value == "" {
		return importmap.DefaultCDNOrigin, nil
	}
	value = strings.TrimSpace(value)
	invalid := errors.New("ESM_SH_ORIGIN must be a valid URL origin")
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil ||
		u.Hostname() == "" || strings.ContainsAny(value, "?#") || (u.EscapedPath() != "" && u.EscapedPath() != "/") {
		return "", invalid
	}
	host := u.Hostname()
	if strings.HasPrefix(u.Host, "[") || strings.Contains(host, ":") {
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.Is6() || !strings.HasPrefix(u.Host, "[") || ip.Zone() != "" {
			return "", invalid
		}
	} else if ascii, err := originHost.ToASCII(host); err != nil || ascii == "." {
		return "", invalid
	}
	if strings.HasSuffix(u.Host, ":") {
		return "", invalid
	}
	if port := u.Port(); port != "" {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return "", invalid
		}
	}
	if u.Scheme == "http" && !strings.EqualFold(host, "localhost") && !net.ParseIP(host).IsLoopback() {
		return "", errors.New("GitHub login tokens require HTTPS or a loopback HTTP origin")
	}
	return u.Scheme + "://" + u.Host, nil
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
	if api.token != "" {
		req.Header.Set("Authorization", "Bearer "+api.token)
	}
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
