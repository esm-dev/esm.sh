package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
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
	sessionTTL        = 30 * 24 * time.Hour
)

var (
	githubOAuthAuthorizeURL = "https://github.com/login/oauth/authorize"
	githubOAuthTokenURL     = "https://github.com/login/oauth/access_token"
	githubUserAPIURL        = "https://api.github.com/user"
	cliLogins               = expirable.NewLRU[string, *cliLogin](4096, nil, 10*time.Minute)
)

type loginState uint8

const (
	loginPending loginState = iota
	loginExchanging
	loginApproved
	loginDenied
)

type cliLogin struct {
	secret  string
	code    string
	mu      sync.Mutex
	fails   int
	state   loginState
	session *githubSession
}

type githubSession struct {
	ID        int64  `json:"id"`
	Login     string `json:"login"`
	ExpiresAt int64  `json:"exp"`
}

func githubOAuthEnabled() bool {
	return config.GitHubClientID != "" && config.GitHubClientSecret != ""
}

func githubSessionKey() []byte {
	sum := sha256.Sum256([]byte("esm.sh/session/" + config.GitHubClientSecret))
	return sum[:]
}

func signGitHubSession(session *githubSession) string {
	payload, _ := json.Marshal(session)
	b64 := btoaUrl(string(payload))
	mac := hmac.New(sha256.New, githubSessionKey())
	mac.Write([]byte(b64))
	return b64 + "." + hex.EncodeToString(mac.Sum(nil))
}

func parseGitHubSession(value string) *githubSession {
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

func requireGitHubLogin(w http.ResponseWriter, r *http.Request) *githubSession {
	w.Header().Set("Cache-Control", "no-store")
	if !githubOAuthEnabled() {
		writeJSONError(w, http.StatusServiceUnavailable, "GitHub OAuth is not configured")
		return nil
	}
	if token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		if session := parseGitHubSession(token); session != nil {
			return session
		}
	}
	w.Header().Set("WWW-Authenticate", "Bearer")
	writeJSON(w, http.StatusUnauthorized, map[string]any{"code": 401, "message": "run esm.sh login first", "login": "/_auth"})
	return nil
}

func cliLoginToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !githubOAuthEnabled() {
		writeJSONError(w, http.StatusServiceUnavailable, "GitHub OAuth is not configured")
		return
	}
	if r.URL.RawQuery == "" {
		if !rateAllowed("cli-login:"+rateClient(r), 10) {
			writeJSONError(w, http.StatusTooManyRequests, "too many login attempts, please try again later")
			return
		}
		id, secret, code := rand.Text(), rand.Text(), rand.Text()[:8]
		cliLogins.Add(id, &cliLogin{secret: secret, code: code})
		writeJSON(w, http.StatusCreated, map[string]string{"id": id, "secret": secret, "code": code[:4] + "-" + code[4:]})
		return
	}
	id := r.URL.Query().Get("code")
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "missing login code")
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
	state, session := attempt.state, attempt.session
	attempt.mu.Unlock()
	if state == loginPending || state == loginExchanging {
		writeJSON(w, http.StatusOK, map[string]bool{"pending": true})
		return
	}
	if !cliLogins.Remove(id) {
		writeJSONError(w, http.StatusGone, "login already collected")
		return
	}
	if state == loginDenied {
		writeJSONError(w, http.StatusForbidden, "GitHub sign-in was not completed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"login": session.Login, "token": signGitHubSession(session)})
}

func githubOAuthLogin(w http.ResponseWriter, r *http.Request, verify bool, logger *log.Logger) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self' "+githubOAuthAuthorizeURL)
	if !verify && r.Header.Get("Authorization") != "" {
		if session := requireGitHubLogin(w, r); session != nil {
			writeJSON(w, http.StatusOK, session)
		}
		return
	}
	if !githubOAuthEnabled() {
		writeJSONError(w, http.StatusServiceUnavailable, "GitHub OAuth is not configured")
		return
	}
	origin := getOrigin(r)
	redirectURI := origin + "/_auth"
	cookie := &http.Cookie{Name: githubStateCookie, Path: "/_auth", HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: strings.HasPrefix(origin, "https://")}
	query := r.URL.Query()
	if verify || !query.Has("state") && !query.Has("code") && !query.Has("error") {
		cookie.Value, cookie.MaxAge = rand.Text(), 600
		params := url.Values{
			"client_id":    {config.GitHubClientID},
			"redirect_uri": {redirectURI},
			"scope":        {"read:user"},
		}
		if verify {
			sessionID := query.Get("code")
			if sessionID == "" {
				writeStatus(w, http.StatusBadRequest, "Missing login code.")
				return
			}
			attempt, ok := cliLogins.Peek(sessionID)
			if !ok {
				writeStatus(w, http.StatusGone, "Login expired. Run esm.sh login again.")
				return
			}
			site := r.Header.Get("Sec-Fetch-Site")
			if site == "cross-site" || site == "same-site" {
				writeStatus(w, http.StatusForbidden, "Open the login link from your terminal.")
				return
			}
			attempt.mu.Lock()
			if attempt.state != loginPending {
				attempt.mu.Unlock()
				writeStatus(w, http.StatusConflict, "Login already submitted. Check your terminal.")
				return
			}
			// The code binds this browser to the terminal that started the login.
			if !query.Has("user_code") {
				attempt.mu.Unlock()
				w.Header().Set("Content-Type", ctHTML)
				fmt.Fprintf(w, `<!DOCTYPE html><title>esm.sh login</title><form><input type="hidden" name="code" value="%s"><p>Enter the code shown by <code>esm.sh login</code> in your terminal.</p><p><strong>Never enter a code that someone else sent you.</strong></p><input aria-label="Terminal code" name="user_code" placeholder="XXXX-XXXX" autocomplete="off" autofocus required> <button>Continue</button></form>`, html.EscapeString(sessionID))
				return
			}
			code := strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(query.Get("user_code")))
			if !hmac.Equal([]byte(code), []byte(attempt.code)) {
				attempt.fails++
				message := "Wrong code. Go back and try again."
				if attempt.fails >= 5 {
					attempt.state = loginDenied
					cliLogins.Remove(sessionID)
					message = "Too many wrong codes. Run esm.sh login again."
				}
				attempt.mu.Unlock()
				writeStatus(w, http.StatusForbidden, message)
				return
			}
			attempt.mu.Unlock()
			params.Set("prompt", "select_account")
			cookie.Value += "." + sessionID
			cookie.Name += "_" + sessionID
		}
		http.SetCookie(w, cookie)
		params.Set("state", cookie.Value)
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
	denied := query.Has("error") || query.Get("code") == ""
	var attempt *cliLogin
	if cli {
		attempt, _ = cliLogins.Get(id)
		if attempt == nil {
			writeStatus(w, http.StatusGone, "Login expired. Run esm.sh login again.")
			return
		}
		attempt.mu.Lock()
		if attempt.state != loginPending {
			attempt.mu.Unlock()
			writeStatus(w, http.StatusConflict, "Login already submitted. Check your terminal.")
			return
		}
		if denied {
			attempt.state = loginDenied
		} else {
			attempt.state = loginExchanging
		}
		attempt.mu.Unlock()
	}
	if denied {
		writeStatus(w, http.StatusBadRequest, "GitHub sign-in was not completed")
		return
	}
	// do not hold attempt.mu here: the CLI polls with it, and a failed exchange must leave the login open for a retry.
	session, err := githubUserSession(query.Get("code"), redirectURI)
	if err != nil {
		if attempt != nil {
			attempt.mu.Lock()
			attempt.state = loginPending
			attempt.mu.Unlock()
		}
		logger.Errorf("GitHub login: %v", err)
		writeStatus(w, http.StatusBadGateway, "Failed to sign in with GitHub. Open the login link from your terminal to try again.")
		return
	}
	session.ExpiresAt = time.Now().Add(sessionTTL).Unix()
	if attempt != nil {
		if current, _ := cliLogins.Peek(id); current != attempt {
			writeStatus(w, http.StatusGone, "Login expired. Run esm.sh login again.")
			return
		}
		attempt.mu.Lock()
		attempt.session, attempt.state = session, loginApproved
		attempt.mu.Unlock()
		writeStatus(w, http.StatusOK, "Signed in as "+session.Login+". You can close this page and return to the CLI.")
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprintln(w, "Your esm.sh session token")
	fmt.Fprintln(w, signGitHubSession(session))
}

func githubRequest(req *http.Request, out any) error {
	res, err := apiHTTPClient.Do(req)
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
		"client_id":     {config.GitHubClientID},
		"client_secret": {config.GitHubClientSecret},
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
