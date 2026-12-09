package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/sessions"
)

type memoryOAuthTransactions struct {
	mu           sync.Mutex
	transactions map[string]memoryOAuthTransaction
	now          func() time.Time
}

type memoryOAuthTransaction struct {
	verifier  string
	expiresAt time.Time
}

func newMemoryOAuthTransactions() *memoryOAuthTransactions {
	return &memoryOAuthTransactions{transactions: make(map[string]memoryOAuthTransaction), now: time.Now}
}

func (m *memoryOAuthTransactions) store(_ context.Context, stateHash, verifier string, expiresAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.transactions[stateHash] = memoryOAuthTransaction{verifier: verifier, expiresAt: expiresAt}
	return nil
}

func (m *memoryOAuthTransactions) consume(_ context.Context, stateHash string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	tx, ok := m.transactions[stateHash]
	if !ok || !m.now().Before(tx.expiresAt) {
		delete(m.transactions, stateHash)
		return "", errors.New("missing or expired transaction")
	}
	delete(m.transactions, stateHash)
	return tx.verifier, nil
}

type oauthFixture struct {
	server       *Server
	transactions *memoryOAuthTransactions
	github       *httptest.Server
	users        func() []string
	verifiers    func() []string
}

func newOAuthFixture(t *testing.T, allowed []string) *oauthFixture {
	t.Helper()
	var mu sync.Mutex
	var users []string
	var verifiers []string
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			if err := r.ParseForm(); err != nil {
				http.Error(w, "invalid form", http.StatusBadRequest)
				return
			}
			mu.Lock()
			verifiers = append(verifiers, r.Form.Get("code_verifier"))
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"test-access-token","token_type":"bearer"}`))
		case "/user":
			mu.Lock()
			users = append(users, r.Header.Get("Authorization"))
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"login":"alice","name":"Alice Example","email":"unused@example.invalid","avatar_url":"https://avatars.example/alice.png"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(github.Close)

	transactions := newMemoryOAuthTransactions()
	server, err := newServer(nil, transactions, ServerConfig{
		Version:            "test",
		GitHubClientID:     "test-client",
		GitHubClientSecret: "test-secret",
		CallbackURL:        "http://dashboard.test/api/auth/callback",
		SessionKey:         strings.Repeat("s", 32),
		AllowedUsers:       allowed,
		FrontendURL:        "http://dashboard.test",
	}, github.URL+"/authorize", github.URL+"/token", github.URL+"/user")
	if err != nil {
		t.Fatalf("newServer: %v", err)
	}
	return &oauthFixture{
		server:       server,
		transactions: transactions,
		github:       github,
		users: func() []string {
			mu.Lock()
			defer mu.Unlock()
			return append([]string(nil), users...)
		},
		verifiers: func() []string {
			mu.Lock()
			defer mu.Unlock()
			return append([]string(nil), verifiers...)
		},
	}
}

func (f *oauthFixture) login(t *testing.T) (string, *http.Cookie, url.Values) {
	t.Helper()
	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/auth/login", nil)
	f.server.withMiddleware(f.server.mux).ServeHTTP(recorder, req)
	if recorder.Code != http.StatusFound {
		t.Fatalf("login status = %d, want %d", recorder.Code, http.StatusFound)
	}
	location, err := url.Parse(recorder.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse authorization URL: %v", err)
	}
	var cookie *http.Cookie
	for _, c := range recorder.Result().Cookies() {
		if c.Name == sessionCookieName {
			cookie = c
			break
		}
	}
	if cookie == nil {
		t.Fatal("login did not set the session cookie")
	}
	return location.Query().Get("state"), cookie, location.Query()
}

func (f *oauthFixture) callback(t *testing.T, state string, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/auth/callback?state="+url.QueryEscape(state)+"&code=one-time-code", nil)
	request.AddCookie(cookie)
	recorder := httptest.NewRecorder()
	f.server.withMiddleware(f.server.mux).ServeHTTP(recorder, request)
	return recorder
}

func TestOAuthLoginUsesRandomStateAndPKCES256(t *testing.T) {
	fixture := newOAuthFixture(t, []string{"alice"})
	state1, _, query1 := fixture.login(t)
	state2, _, query2 := fixture.login(t)
	if len(state1) != 43 || len(state2) != 43 || state1 == state2 {
		t.Fatalf("expected distinct 32-byte URL-safe states, got lengths %d and %d", len(state1), len(state2))
	}
	for _, query := range []url.Values{query1, query2} {
		if query.Get("code_challenge_method") != "S256" || query.Get("code_challenge") == "" {
			t.Fatalf("missing S256 PKCE challenge in authorization URL: %v", query)
		}
	}
}

func TestOAuthCallbackConsumesStateAndUsesPKCEVerifier(t *testing.T) {
	fixture := newOAuthFixture(t, []string{" ALICE "})
	state, cookie, query := fixture.login(t)
	stateDigest := sha256.Sum256([]byte(state))
	stateHash := hex.EncodeToString(stateDigest[:])
	fixture.transactions.mu.Lock()
	transaction := fixture.transactions.transactions[stateHash]
	fixture.transactions.mu.Unlock()
	challengeDigest := sha256.Sum256([]byte(transaction.verifier))
	if got, want := query.Get("code_challenge"), base64.RawURLEncoding.EncodeToString(challengeDigest[:]); got != want {
		t.Fatalf("PKCE challenge mismatch: got %q", got)
	}

	response := fixture.callback(t, state, cookie)
	if response.Code != http.StatusFound {
		t.Fatalf("callback status = %d, want redirect; body=%s", response.Code, response.Body.String())
	}
	if got := response.Header().Get("Location"); got != "http://dashboard.test" {
		t.Fatalf("callback redirect = %q", got)
	}
	if got := fixture.verifiers(); len(got) != 1 || got[0] != transaction.verifier {
		t.Fatalf("token exchange did not use the stored PKCE verifier")
	}
	for _, authenticatedCookie := range response.Result().Cookies() {
		if authenticatedCookie.Name != sessionCookieName {
			continue
		}
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		request.AddCookie(authenticatedCookie)
		session, err := fixture.server.store.Get(request, sessionCookieName)
		if err != nil {
			t.Fatalf("decode authenticated session: %v", err)
		}
		if _, exists := session.Values["user_email"]; exists {
			t.Fatal("authenticated session stored unnecessary email data")
		}
	}

	// A replay using the original signed browser cookie must fail because the
	// corresponding server-side transaction was atomically consumed.
	replayed := fixture.callback(t, state, cookie)
	if replayed.Code != http.StatusBadRequest {
		t.Fatalf("replayed callback status = %d, want 400", replayed.Code)
	}
	if got := fixture.verifiers(); len(got) != 1 {
		t.Fatalf("replay reached token exchange: %d exchanges", len(got))
	}
}

func TestOAuthCallbackRejectsMissingInvalidAndExpiredState(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		fixture := newOAuthFixture(t, []string{"alice"})
		_, cookie, _ := fixture.login(t)
		response := fixture.callback(t, "", cookie)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", response.Code)
		}
	})
	t.Run("invalid", func(t *testing.T) {
		fixture := newOAuthFixture(t, []string{"alice"})
		_, cookie, _ := fixture.login(t)
		response := fixture.callback(t, "not-the-issued-state", cookie)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", response.Code)
		}
	})
	t.Run("expired", func(t *testing.T) {
		fixture := newOAuthFixture(t, []string{"alice"})
		state, cookie, _ := fixture.login(t)
		fixture.server.now = func() time.Time { return time.Now().Add(oauthStateTTL + time.Second) }
		fixture.transactions.now = fixture.server.now
		response := fixture.callback(t, state, cookie)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", response.Code)
		}
	})
}

func TestOAuthCallbackDeniesEmptyOrNonMatchingAllowList(t *testing.T) {
	for name, allowed := range map[string][]string{"empty": nil, "non-matching": {"bob"}} {
		t.Run(name, func(t *testing.T) {
			fixture := newOAuthFixture(t, allowed)
			state, cookie, _ := fixture.login(t)
			response := fixture.callback(t, state, cookie)
			if response.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403", response.Code)
			}
		})
	}
}

func TestCORSAllowListAndPreflight(t *testing.T) {
	fixture := newOAuthFixture(t, []string{"alice"})
	base := fixture.server.withMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))

	allowed := httptest.NewRequest(http.MethodGet, "/", nil)
	allowed.Header.Set("Origin", "http://dashboard.test")
	allowedResponse := httptest.NewRecorder()
	base.ServeHTTP(allowedResponse, allowed)
	if got := allowedResponse.Header().Get("Access-Control-Allow-Origin"); got != "http://dashboard.test" {
		t.Fatalf("allowed origin header = %q", got)
	}

	denied := httptest.NewRequest(http.MethodGet, "/", nil)
	denied.Header.Set("Origin", "https://attacker.example")
	deniedResponse := httptest.NewRecorder()
	base.ServeHTTP(deniedResponse, denied)
	if got := deniedResponse.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("disallowed origin received CORS permission %q", got)
	}

	preflight := httptest.NewRequest(http.MethodOptions, "/api/auth/logout", nil)
	preflight.Header.Set("Origin", "https://attacker.example")
	preflightResponse := httptest.NewRecorder()
	base.ServeHTTP(preflightResponse, preflight)
	if preflightResponse.Code != http.StatusForbidden {
		t.Fatalf("disallowed preflight status = %d, want 403", preflightResponse.Code)
	}
}

func TestCookieAuthenticatedPostRequiresSameOrigin(t *testing.T) {
	fixture := newOAuthFixture(t, []string{"alice"})
	handler := fixture.server.requireSameOrigin(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })

	for _, tc := range []struct {
		name       string
		origin     string
		referer    string
		fetchSite  string
		wantStatus int
	}{
		{name: "same origin", origin: "http://dashboard.test", wantStatus: http.StatusNoContent},
		{name: "same-origin referer fallback", referer: "http://dashboard.test/settings", wantStatus: http.StatusNoContent},
		{name: "cross origin", origin: "https://attacker.example", wantStatus: http.StatusForbidden},
		{name: "missing origin and referer", wantStatus: http.StatusForbidden},
		{name: "cross-site fetch metadata", origin: "http://dashboard.test", fetchSite: "cross-site", wantStatus: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/auth/logout", nil)
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if tc.referer != "" {
				req.Header.Set("Referer", tc.referer)
			}
			if tc.fetchSite != "" {
				req.Header.Set("Sec-Fetch-Site", tc.fetchSite)
			}
			recorder := httptest.NewRecorder()
			handler(recorder, req)
			if recorder.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d", recorder.Code, tc.wantStatus)
			}
		})
	}
}

func TestSessionCookieOptionsAndMinimalUserPayload(t *testing.T) {
	fixture := newOAuthFixture(t, []string{"alice"})
	options := fixture.server.store.Options
	if options.MaxAge != int(sessionMaxAge.Seconds()) || options.SameSite != http.SameSiteLaxMode || !options.HttpOnly {
		t.Fatalf("unexpected session options: %+v", options)
	}
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/auth/login", nil)
	fixture.server.withMiddleware(fixture.server.mux).ServeHTTP(response, request)
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == sessionCookieName && cookie.MaxAge != int(sessionMaxAge.Seconds()) {
			t.Fatalf("browser cookie MaxAge = %d, want %d", cookie.MaxAge, int(sessionMaxAge.Seconds()))
		}
	}
}

func TestHandleUserDoesNotReturnEmail(t *testing.T) {
	fixture := newOAuthFixture(t, []string{"alice"})
	session := sessions.NewSession(fixture.server.store, sessionCookieName)
	session.Values["authenticated"] = true
	session.Values["user_login"] = "alice"
	session.Values["user_name"] = "Alice"
	session.Values["user_avatar"] = "https://avatars.example/alice.png"
	request := httptest.NewRequest(http.MethodGet, "/api/auth/user", nil)
	response := httptest.NewRecorder()
	if err := fixture.server.store.Save(request, response, session); err != nil {
		t.Fatalf("save session: %v", err)
	}
	cookies := response.Result().Cookies()
	request = httptest.NewRequest(http.MethodGet, "/api/auth/user", nil)
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	response = httptest.NewRecorder()
	fixture.server.withMiddleware(fixture.server.mux).ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d", response.Code)
	}
	var payload map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if _, exists := payload["email"]; exists {
		t.Fatal("user response exposed email")
	}
}

func TestNewServerRejectsWeakSessionKeyAndUnsafeProductionSettings(t *testing.T) {
	transactions := newMemoryOAuthTransactions()
	base := ServerConfig{SessionKey: strings.Repeat("x", 32), FrontendURL: "https://dashboard.test", SecureCookies: true, Production: true, AllowedUsers: []string{"alice"}}
	if _, err := newServer(nil, transactions, ServerConfig{SessionKey: "short", FrontendURL: "http://localhost:3000"}, "a", "t", "u"); err == nil {
		t.Fatal("weak session key was accepted")
	}
	base.AllowedUsers = nil
	if _, err := newServer(nil, transactions, base, "a", "t", "u"); err == nil {
		t.Fatal("production server accepted an empty allow-list")
	}
}

func TestProductionSessionCookieIsSecure(t *testing.T) {
	server, err := newServer(nil, newMemoryOAuthTransactions(), ServerConfig{
		SessionKey: strings.Repeat("s", 32), FrontendURL: "https://dashboard.test",
		SecureCookies: true, Production: true, AllowedUsers: []string{"alice"},
	}, "a", "t", "u")
	if err != nil {
		t.Fatalf("newServer: %v", err)
	}
	if !server.store.Options.Secure || !server.store.Options.HttpOnly || server.store.Options.MaxAge != int(sessionMaxAge.Seconds()) {
		t.Fatalf("production session cookie options are unsafe: %+v", server.store.Options)
	}
}

func TestSessionCookieTamperingIsRejected(t *testing.T) {
	fixture := newOAuthFixture(t, []string{"alice"})
	session := sessions.NewSession(fixture.server.store, sessionCookieName)
	session.Values["authenticated"] = true
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	response := httptest.NewRecorder()
	if err := fixture.server.store.Save(request, response, session); err != nil {
		t.Fatalf("save session: %v", err)
	}
	cookie := response.Result().Cookies()[0]
	value := []byte(cookie.Value)
	if value[0] == 'A' {
		value[0] = 'B'
	} else {
		value[0] = 'A'
	}
	request = httptest.NewRequest(http.MethodGet, "/", nil)
	request.AddCookie(&http.Cookie{Name: cookie.Name, Value: string(value)})
	if _, err := fixture.server.store.Get(request, sessionCookieName); err == nil {
		t.Fatal("tampered signed/encrypted session cookie was accepted")
	}
}
