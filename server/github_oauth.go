package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ije/gox/log"
)

const (
	githubSessionCookie   = "purge_session"
	purgeOAuthStateCookie = "purge_oauth_state"
	cliTokenTTL           = 30 * 24 * time.Hour
	purgeSessionTTL       = 24 * time.Hour
	purgeOAuthStateTTL    = 10 * time.Minute
	purgeOAuthScope       = "read:user"
)

var (
	githubOAuthAuthorizeURL = "https://github.com/login/oauth/authorize"
	githubOAuthTokenURL     = "https://github.com/login/oauth/access_token"
	githubUserAPIURL        = "https://api.github.com/user"
)

type githubSession struct {
	ID        int64  `json:"id"`
	Login     string `json:"login"`
	ExpiresAt int64  `json:"exp"`
}

func githubOAuthEnabled() bool {
	return config.GithubClientID != "" && config.GithubClientSecret != ""
}

func githubSessionKey() []byte {
	sum := sha256.Sum256([]byte("esm.sh/purge-session/" + config.GithubClientSecret))
	return sum[:]
}

func signGithubSession(session *githubSession) string {
	payload, _ := json.Marshal(session)
	b64 := btoaUrl(string(payload))
	mac := hmac.New(sha256.New, githubSessionKey())
	mac.Write([]byte(b64))
	return b64 + "." + hex.EncodeToString(mac.Sum(nil))
}

func parseGithubSession(value string) *githubSession {
	i := strings.LastIndexByte(value, '.')
	if i <= 0 || !githubOAuthEnabled() {
		return nil
	}
	b64, sig := value[:i], value[i+1:]
	mac := hmac.New(sha256.New, githubSessionKey())
	mac.Write([]byte(b64))
	if !hmac.Equal([]byte(sig), []byte(hex.EncodeToString(mac.Sum(nil)))) {
		return nil
	}
	raw, err := atobUrl(b64)
	if err != nil {
		return nil
	}
	var session githubSession
	if err := json.Unmarshal([]byte(raw), &session); err != nil {
		return nil
	}
	if session.Login == "" || time.Now().Unix() >= session.ExpiresAt {
		return nil
	}
	return &session
}

func githubSessionFromRequest(r *http.Request) *githubSession {
	if token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		return parseGithubSession(token)
	}
	cookie, err := r.Cookie(githubSessionCookie)
	if err != nil {
		return nil
	}
	return parseGithubSession(cookie.Value)
}

func setPurgeCookie(w http.ResponseWriter, r *http.Request, name string, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/purge",
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   strings.HasPrefix(getOrigin(r), "https://"),
	})
}

func purgeRedirect(w http.ResponseWriter, location string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Location", location)
	w.WriteHeader(http.StatusFound)
}

func githubOAuthLogin(w http.ResponseWriter, r *http.Request) {
	if !githubOAuthEnabled() {
		writeStatus(w, 404, "GitHub OAuth is not configured")
		return
	}
	state := randomHex(16)
	if r.URL.Path == "/login" {
		state = "cli." + state
	}
	setPurgeCookie(w, r, purgeOAuthStateCookie, state, int(purgeOAuthStateTTL.Seconds()))
	query := url.Values{
		"client_id":    {config.GithubClientID},
		"redirect_uri": {getOrigin(r) + "/purge/callback"},
		"scope":        {purgeOAuthScope},
		"state":        {state},
	}
	purgeRedirect(w, githubOAuthAuthorizeURL+"?"+query.Encode())
}

func githubOAuthCallback(w http.ResponseWriter, r *http.Request, logger *log.Logger) {
	if !githubOAuthEnabled() {
		writeStatus(w, 404, "GitHub OAuth is not configured")
		return
	}
	fail := func(message string) {
		purgeRedirect(w, "/purge?error="+url.QueryEscape(message))
	}
	stateCookie, err := r.Cookie(purgeOAuthStateCookie)
	if err != nil || stateCookie.Value == "" || stateCookie.Value != r.URL.Query().Get("state") {
		fail("invalid oauth state")
		return
	}
	setPurgeCookie(w, r, purgeOAuthStateCookie, "", -1)
	code := r.URL.Query().Get("code")
	if code == "" {
		fail("missing oauth code")
		return
	}
	session, err := githubUserSession(code, getOrigin(r)+"/purge/callback")
	if err != nil {
		logger.Errorf("purge oauth callback: %v", err)
		fail("failed to sign in with GitHub")
		return
	}
	if strings.HasPrefix(stateCookie.Value, "cli.") {
		session.ExpiresAt = time.Now().Add(cliTokenTTL).Unix()
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		fmt.Fprintln(w, "Paste this session token into esm.sh login:")
		fmt.Fprintln(w, signGithubSession(session))
		return
	}
	session.ExpiresAt = time.Now().Add(purgeSessionTTL).Unix()
	setPurgeCookie(w, r, githubSessionCookie, signGithubSession(session), int(purgeSessionTTL.Seconds()))
	purgeRedirect(w, "/purge")
}

func purgeOAuthLogout(w http.ResponseWriter, r *http.Request) {
	setPurgeCookie(w, r, githubSessionCookie, "", -1)
	purgeRedirect(w, "/purge")
}

func githubRequest(req *http.Request, out any) error {
	res, err := purgeHTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, MB))
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", req.URL, res.Status)
	}
	return json.Unmarshal(body, out)
}

func githubUserSession(code string, redirectURI string) (*githubSession, error) {
	form := url.Values{
		"client_id":     {config.GithubClientID},
		"client_secret": {config.GithubClientSecret},
		"code":          {code},
		"redirect_uri":  {redirectURI},
	}
	req, err := http.NewRequest(http.MethodPost, githubOAuthTokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	var token struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	if err := githubRequest(req, &token); err != nil {
		return nil, err
	}
	if token.AccessToken == "" {
		if token.Error != "" {
			return nil, errors.New(token.Error)
		}
		return nil, errors.New("empty access token")
	}

	req, err = http.NewRequest(http.MethodGet, githubUserAPIURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+token.AccessToken)
	var user githubSession
	if err := githubRequest(req, &user); err != nil {
		return nil, err
	}
	if user.Login == "" || user.ID <= 0 {
		return nil, errors.New("invalid GitHub user")
	}
	return &user, nil
}
