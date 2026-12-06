package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/golang-lru/v2/expirable"
	"github.com/ije/gox/log"
)

const (
	githubStateCookie = "github_oauth_state"
	cliTokenTTL       = 30 * 24 * time.Hour
)

var (
	githubOAuthAuthorizeURL = "https://github.com/login/oauth/authorize"
	githubOAuthTokenURL     = "https://github.com/login/oauth/access_token"
	githubUserAPIURL        = "https://api.github.com/user"
	cliLogins               = expirable.NewLRU[string, *cliLogin](1024, nil, 10*time.Minute)
)

type cliLogin struct {
	secret  string
	mu      sync.Mutex
	done    bool
	session *githubSession
}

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
	if session.ID <= 0 || session.Login == "" || time.Now().Unix() >= session.ExpiresAt {
		return nil
	}
	return &session
}

func requireGithubLogin(w http.ResponseWriter, r *http.Request) *githubSession {
	w.Header().Set("Cache-Control", "no-store")
	if !githubOAuthEnabled() {
		writeJSONError(w, http.StatusServiceUnavailable, "GitHub OAuth is not configured")
		return nil
	}
	if token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		if session := parseGithubSession(token); session != nil {
			return session
		}
	}
	w.Header().Set("WWW-Authenticate", "Bearer")
	writeJSON(w, http.StatusUnauthorized, map[string]any{"code": 401, "message": "run esm.sh login first", "login": "/auth"})
	return nil
}

func cliLoginToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !githubOAuthEnabled() {
		writeJSONError(w, http.StatusServiceUnavailable, "GitHub OAuth is not configured")
		return
	}
	id := r.URL.Query().Get("id")
	if id == "" {
		id, secret := rand.Text(), rand.Text()
		cliLogins.Add(id, &cliLogin{secret: secret})
		writeJSON(w, http.StatusCreated, map[string]string{"id": id, "secret": secret})
		return
	}
	attempt, ok := cliLogins.Get(id)
	if !ok {
		writeJSONError(w, http.StatusGone, "login expired, run esm.sh login again")
		return
	}
	secret, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !bearer || !hmac.Equal([]byte(secret), []byte(attempt.secret)) {
		writeJSONError(w, http.StatusUnauthorized, "invalid login secret")
		return
	}
	attempt.mu.Lock()
	defer attempt.mu.Unlock()
	if !attempt.done {
		writeJSON(w, http.StatusOK, map[string]bool{"pending": true})
		return
	}
	if !cliLogins.Remove(id) {
		writeJSONError(w, http.StatusGone, "login already collected")
		return
	}
	if attempt.session == nil {
		writeJSONError(w, http.StatusForbidden, "GitHub sign-in was not completed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"login": attempt.session.Login, "token": signGithubSession(attempt.session)})
}

func githubOAuthLogin(w http.ResponseWriter, r *http.Request, logger *log.Logger) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'")
	if r.Header.Get("Authorization") != "" {
		if session := requireGithubLogin(w, r); session != nil {
			writeJSON(w, http.StatusOK, session)
		}
		return
	}
	if !githubOAuthEnabled() {
		writeJSONError(w, http.StatusServiceUnavailable, "GitHub OAuth is not configured")
		return
	}
	origin := getOrigin(r)
	redirectURI := origin + "/auth"
	cookie := &http.Cookie{Name: githubStateCookie, Path: "/auth", HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: strings.HasPrefix(origin, "https://")}
	query := r.URL.Query()
	if !query.Has("state") && !query.Has("code") && !query.Has("error") {
		cookie.Value, cookie.MaxAge = rand.Text(), 600
		if query.Has("session") {
			id := query.Get("session")
			if _, ok := cliLogins.Peek(id); !ok {
				writeStatus(w, http.StatusGone, "Login expired. Run esm.sh login again.")
				return
			}
			if r.Method != http.MethodPost {
				w.Header().Set("Content-Type", ctHTML)
				fmt.Fprintf(w, `<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Sign in to the esm.sh CLI</title><h1>Sign in to the esm.sh CLI</h1>
<p>Continue only if your terminal shows <strong>%s</strong>.</p>
<p>This lets the CLI deploy websites and purge packages with your GitHub account.</p>
<form method="post"><button>Continue with GitHub</button></form></html>`, id[:8])
				return
			}
			cookie.Value += "." + id
			cookie.Name += "_" + id
		}
		http.SetCookie(w, cookie)
		params := url.Values{
			"client_id":    {config.GithubClientID},
			"redirect_uri": {redirectURI},
			"scope":        {"read:user"},
			"state":        {cookie.Value},
		}
		http.Redirect(w, r, githubOAuthAuthorizeURL+"?"+params.Encode(), http.StatusFound)
		return
	}
	state := query.Get("state")
	_, id, cli := strings.Cut(state, ".")
	if cli {
		cookie.Name += "_" + id
	}
	stored, err := r.Cookie(cookie.Name)
	if err != nil || state == "" || stored.Value != state {
		writeStatus(w, http.StatusBadRequest, "invalid OAuth state")
		return
	}
	cookie.MaxAge = -1
	http.SetCookie(w, cookie)
	var attempt *cliLogin
	if cli {
		attempt, _ = cliLogins.Get(id)
		if attempt == nil {
			writeStatus(w, http.StatusGone, "Login expired. Run esm.sh login again.")
			return
		}
		attempt.mu.Lock()
		defer attempt.mu.Unlock()
		if attempt.done {
			writeStatus(w, http.StatusConflict, "Login already completed.")
			return
		}
		attempt.done = true
	}
	if query.Has("error") || query.Get("code") == "" {
		writeStatus(w, http.StatusBadRequest, "GitHub sign-in was not completed")
		return
	}
	session, err := githubUserSession(query.Get("code"), redirectURI)
	if err != nil {
		logger.Errorf("GitHub login: %v", err)
		writeJSONError(w, http.StatusBadGateway, "failed to sign in with GitHub")
		return
	}
	session.ExpiresAt = time.Now().Add(cliTokenTTL).Unix()
	if attempt != nil {
		attempt.session = session
		writeStatus(w, http.StatusOK, "Signed in as "+session.Login+". You can close this page and return to the CLI.")
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprintln(w, "Your esm.sh session token")
	fmt.Fprintln(w, signGithubSession(session))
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
