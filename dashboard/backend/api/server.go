// Updated to trigger workflow build-dashboard
package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/TripleAze/chainguard/dashboard/backend/db"
	"github.com/TripleAze/chainguard/dashboard/backend/models"
	"github.com/gorilla/sessions"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/github"
)

// Server holds shared dependencies
type Server struct {
	pool               *pgxpool.Pool
	ingestKey          string
	version            string
	oauthCfg           *oauth2.Config
	store              *sessions.CookieStore
	allowedUsers       map[string]bool
	frontendURL        string
	allowedOrigin      string
	oauthTransactions  oauthTransactionStore
	githubUserEndpoint string
	now                func() time.Time
	mux                *http.ServeMux
}

const (
	sessionCookieName = "chainguard-session"
	sessionMaxAge     = 7 * 24 * time.Hour
	oauthStateTTL     = 5 * time.Minute
)

type ServerConfig struct {
	IngestKey          string
	Version            string
	GitHubClientID     string
	GitHubClientSecret string
	CallbackURL        string
	SessionKey         string
	AllowedUsers       []string
	FrontendURL        string
	SessionDomain      string
	SecureCookies      bool
	Production         bool
}

type oauthTransactionStore interface {
	store(ctx context.Context, stateHash, verifier string, expiresAt time.Time) error
	consume(ctx context.Context, stateHash string) (string, error)
}

type postgresOAuthTransactions struct{ pool *pgxpool.Pool }

func (p postgresOAuthTransactions) store(ctx context.Context, stateHash, verifier string, expiresAt time.Time) error {
	return db.StoreOAuthTransaction(ctx, p.pool, stateHash, verifier, expiresAt)
}

func (p postgresOAuthTransactions) consume(ctx context.Context, stateHash string) (string, error) {
	return db.ConsumeOAuthTransaction(ctx, p.pool, stateHash)
}

// NewServer wires up all routes and validates the security-critical settings.
func NewServer(pool *pgxpool.Pool, cfg ServerConfig) (*Server, error) {
	return newServer(pool, postgresOAuthTransactions{pool: pool}, cfg, github.Endpoint.AuthURL, github.Endpoint.TokenURL, "https://api.github.com/user")
}

func newServer(pool *pgxpool.Pool, transactions oauthTransactionStore, cfg ServerConfig, authURL, tokenURL, githubUserEndpoint string) (*Server, error) {
	if len([]byte(cfg.SessionKey)) < 32 {
		return nil, errors.New("SESSION_KEY must contain at least 32 bytes")
	}
	allowedOrigin, err := canonicalOrigin(cfg.FrontendURL)
	if err != nil {
		return nil, fmt.Errorf("invalid FRONTEND_URL: %w", err)
	}
	if cfg.Production && (!cfg.SecureCookies || !strings.HasPrefix(strings.ToLower(cfg.FrontendURL), "https://")) {
		return nil, errors.New("production requires HTTPS FRONTEND_URL and SECURE_COOKIES=true")
	}

	oauthCfg := &oauth2.Config{
		ClientID:     cfg.GitHubClientID,
		ClientSecret: cfg.GitHubClientSecret,
		RedirectURL:  cfg.CallbackURL,
		Scopes:       []string{"read:user"},
		Endpoint:     oauth2.Endpoint{AuthURL: authURL, TokenURL: tokenURL},
	}

	hashKey := []byte(cfg.SessionKey)
	keyDeriver := hmac.New(sha256.New, hashKey)
	_, _ = keyDeriver.Write([]byte("chainguard-session-encryption-v1"))
	store := sessions.NewCookieStore(hashKey, keyDeriver.Sum(nil))
	store.MaxAge(int(sessionMaxAge.Seconds()))
	store.Options = &sessions.Options{
		Path:     "/",
		MaxAge:   int(sessionMaxAge.Seconds()),
		HttpOnly: true,
		Secure:   cfg.SecureCookies,
		SameSite: http.SameSiteLaxMode,
		Domain:   cfg.SessionDomain,
	}

	allowedUsersMap := make(map[string]bool)
	for _, u := range cfg.AllowedUsers {
		u = strings.ToLower(strings.TrimSpace(u))
		if u != "" {
			allowedUsersMap[u] = true
		}
	}
	if cfg.Production && len(allowedUsersMap) == 0 {
		return nil, errors.New("GITHUB_ALLOWED_USERS must be configured in production")
	}

	s := &Server{
		pool:               pool,
		ingestKey:          cfg.IngestKey,
		version:            cfg.Version,
		oauthCfg:           oauthCfg,
		store:              store,
		allowedUsers:       allowedUsersMap,
		frontendURL:        cfg.FrontendURL,
		allowedOrigin:      allowedOrigin,
		oauthTransactions:  transactions,
		githubUserEndpoint: githubUserEndpoint,
		now:                time.Now,
		mux:                http.NewServeMux(),
	}
	s.routes()
	return s, nil
}

// Listen starts the HTTP server
func (s *Server) Listen(addr string) error {
	return http.ListenAndServe(addr, s.withMiddleware(s.mux))
}

// routes registers all HTTP endpoints
func (s *Server) routes() {
	// Public
	s.mux.HandleFunc("GET /health", s.handleHealth)
	s.mux.HandleFunc("GET /api/auth/login", s.handleLogin)
	s.mux.HandleFunc("GET /api/auth/callback", s.handleCallback)

	// Ingest endpoint — requires API key (called by CI)
	s.mux.HandleFunc("POST /api/ingest", s.requireAPIKey(s.handleIngest))

	// Dashboard API — requires user auth
	s.mux.HandleFunc("GET /api/auth/user", s.requireAuth(s.handleUser))
	s.mux.HandleFunc("POST /api/auth/logout", s.requireAuth(s.requireSameOrigin(s.handleLogout)))
	s.mux.HandleFunc("GET /api/releases", s.requireAuth(s.handleListReleases))
	s.mux.HandleFunc("GET /api/releases/{digest}", s.requireAuth(s.handleGetRelease))
	s.mux.HandleFunc("GET /api/stats", s.requireAuth(s.handleStats))
	s.mux.HandleFunc("GET /api/stats/cve-trend", s.requireAuth(s.handleCVETrend))
}

// ── Middleware ────────────────────────────────────────────────────────────────

func (s *Server) withMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin == s.allowedOrigin && origin != "" {
			w.Header().Set("Access-Control-Allow-Origin", s.allowedOrigin)
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
		}
		if origin != "" {
			w.Header().Add("Vary", "Origin")
		}
		if r.Method == http.MethodOptions {
			if origin != s.allowedOrigin || origin == "" {
				s.writeError(w, http.StatusForbidden, "origin is not allowed")
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) requireSameOrigin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin == "" {
			if referer, err := url.Parse(r.Header.Get("Referer")); err == nil {
				origin = referer.Scheme + "://" + referer.Host
			}
		}
		if origin != s.allowedOrigin || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			s.writeError(w, http.StatusForbidden, "cross-origin request rejected")
			return
		}
		next(w, r)
	}
}

func (s *Server) requireAPIKey(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		key := strings.TrimPrefix(auth, "Bearer ")
		if key == "" || key != s.ingestKey {
			s.writeError(w, http.StatusUnauthorized, "invalid ingest key")
			return
		}
		next(w, r)
	}
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		session, err := s.store.Get(r, sessionCookieName)
		if err != nil {
			s.writeError(w, http.StatusUnauthorized, "invalid session")
			return
		}

		if auth, ok := session.Values["authenticated"].(bool); !ok || !auth {
			s.writeError(w, http.StatusUnauthorized, "not authenticated")
			return
		}

		userLogin, ok := session.Values["user_login"].(string)
		if !ok {
			s.writeError(w, http.StatusUnauthorized, "invalid user session")
			return
		}
		if !s.isAllowedUser(userLogin) {
			s.writeError(w, http.StatusForbidden, "access denied: this GitHub account is not authorized")
			return
		}

		next(w, r)
	}
}

// ── Handlers ──────────────────────────────────────────────────────────────────

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	session, err := s.store.Get(r, sessionCookieName)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "failed to get session")
		return
	}

	state, err := randomToken(32)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "failed to create OAuth transaction")
		return
	}
	verifier, err := randomToken(32)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "failed to create OAuth transaction")
		return
	}
	challengeBytes := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(challengeBytes[:])
	stateHashBytes := sha256.Sum256([]byte(state))
	stateHash := hex.EncodeToString(stateHashBytes[:])
	expiresAt := s.now().Add(oauthStateTTL)
	if err := s.oauthTransactions.store(r.Context(), stateHash, verifier, expiresAt); err != nil {
		s.writeError(w, http.StatusInternalServerError, "failed to create OAuth transaction")
		return
	}
	session.Values["oauth_state_hash"] = stateHash
	session.Values["oauth_state_expires"] = expiresAt.Unix()
	if err := session.Save(r, w); err != nil {
		s.writeError(w, http.StatusInternalServerError, "failed to save session")
		return
	}

	http.Redirect(w, r, s.oauthCfg.AuthCodeURL(state,
		oauth2.SetAuthURLParam("code_challenge", challenge),
		oauth2.SetAuthURLParam("code_challenge_method", "S256")), http.StatusFound)
}

func (s *Server) handleCallback(w http.ResponseWriter, r *http.Request) {
	session, err := s.store.Get(r, sessionCookieName)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "failed to get session")
		return
	}

	state := r.URL.Query().Get("state")
	stateHash, ok := session.Values["oauth_state_hash"].(string)
	expiresAt, expiryOK := session.Values["oauth_state_expires"].(int64)
	if state == "" || !ok || !expiryOK || s.now().Unix() >= expiresAt {
		s.writeError(w, http.StatusBadRequest, "invalid state parameter")
		return
	}
	stateHashBytes := sha256.Sum256([]byte(state))
	providedHash := hex.EncodeToString(stateHashBytes[:])
	if subtle.ConstantTimeCompare([]byte(stateHash), []byte(providedHash)) != 1 {
		s.writeError(w, http.StatusBadRequest, "invalid state parameter")
		return
	}

	verifier, err := s.oauthTransactions.consume(r.Context(), stateHash)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid state parameter")
		return
	}
	delete(session.Values, "oauth_state_hash")
	delete(session.Values, "oauth_state_expires")
	if err := session.Save(r, w); err != nil {
		s.writeError(w, http.StatusInternalServerError, "failed to consume OAuth transaction")
		return
	}
	if r.URL.Query().Get("error") != "" {
		s.writeError(w, http.StatusBadRequest, "GitHub authorization was not completed")
		return
	}

	code := r.URL.Query().Get("code")
	if code == "" {
		s.writeError(w, http.StatusBadRequest, "missing authorization code")
		return
	}
	token, err := s.oauthCfg.Exchange(r.Context(), code, oauth2.SetAuthURLParam("code_verifier", verifier))
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "failed to exchange code for token")
		return
	}

	client := s.oauthCfg.Client(r.Context(), token)
	resp, err := client.Get(s.githubUserEndpoint)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "failed to get user info")
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		s.writeError(w, http.StatusInternalServerError, "failed to get user info")
		return
	}

	var githubUser struct {
		Login     string `json:"login"`
		ID        int    `json:"id"`
		Name      string `json:"name"`
		AvatarURL string `json:"avatar_url"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&githubUser); err != nil {
		s.writeError(w, http.StatusInternalServerError, "failed to parse user info")
		return
	}

	if !s.isAllowedUser(githubUser.Login) {
		session.Values["authenticated"] = false
		session.Options.MaxAge = -1
		_ = session.Save(r, w)
		s.writeError(w, http.StatusForbidden, "access denied: this GitHub account is not authorized")
		return
	}

	session.Values["authenticated"] = true
	session.Values["user_login"] = strings.ToLower(githubUser.Login)
	session.Values["user_name"] = githubUser.Name
	session.Values["user_avatar"] = githubUser.AvatarURL
	if err := session.Save(r, w); err != nil {
		s.writeError(w, http.StatusInternalServerError, "failed to save session")
		return
	}

	http.Redirect(w, r, s.frontendURL, http.StatusFound)
}

func (s *Server) handleUser(w http.ResponseWriter, r *http.Request) {
	session, err := s.store.Get(r, sessionCookieName)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "failed to get session")
		return
	}

	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"login":  session.Values["user_login"],
		"name":   session.Values["user_name"],
		"avatar": session.Values["user_avatar"],
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	session, err := s.store.Get(r, sessionCookieName)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, "failed to get session")
		return
	}

	session.Values["authenticated"] = false
	delete(session.Values, "user_login")
	delete(session.Values, "user_name")
	delete(session.Values, "user_avatar")
	session.Options.MaxAge = -1

	if err := session.Save(r, w); err != nil {
		s.writeError(w, http.StatusInternalServerError, "failed to save session")
		return
	}

	s.writeJSON(w, http.StatusOK, map[string]string{"status": "logged out"})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, map[string]string{
		"status":  "ok",
		"version": s.version,
	})
}

// POST /api/ingest
// Called by CI with chaincheck JSON report + GitHub context
func (s *Server) handleIngest(w http.ResponseWriter, r *http.Request) {
	var req models.IngestRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}

	// Parse the inner chaincheck report
	var report models.ChaincheckReport
	if err := json.Unmarshal(req.Report, &report); err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid chaincheck report: "+err.Error())
		return
	}

	// Parse built_at timestamp
	builtAt, err := time.Parse(time.RFC3339, req.BuiltAt)
	if err != nil {
		builtAt = time.Now()
	}

	// Map to DB model
	release := &models.Release{
		ImageRef:    report.Image,
		Digest:      report.Digest,
		GitCommit:   req.GitCommit,
		GitRef:      req.GitRef,
		WorkflowRun: req.WorkflowRun,
		BuiltAt:     builtAt,
		Passed:      report.Passed,
		Overall:     report.Overall,

		SigPassed: report.Signature.Passed,
		SigDetail: report.Signature.Detail,

		SBOMPassed:   report.SBOM.Passed,
		SBOMPackages: report.SBOM.PackageCount,
		SBOMFormat:   report.SBOM.Format,
		SBOMVersion:  report.SBOM.SPDXVersion,

		VulnPassed:   report.VulnScan.Passed,
		VulnCritical: report.VulnScan.Summary.Critical,
		VulnHigh:     report.VulnScan.Summary.High,
		VulnMedium:   report.VulnScan.Summary.Medium,
		VulnLow:      report.VulnScan.Summary.Low,
		VulnScanner:  fmt.Sprintf("%s %s", report.VulnScan.Scanner, report.VulnScan.ScannerVersion),
		VulnDBDate:   report.VulnScan.DBBuiltAt,

		ProvPassed:  report.Provenance.Passed,
		ProvCommit:  report.Provenance.SourceCommit,
		ProvRef:     report.Provenance.SourceRef,
		ProvBuilder: report.Provenance.BuilderID,
		SLSALevel:   report.Provenance.SLSALevel,

		RawReport: req.Report,
	}

	if err := db.InsertRelease(r.Context(), s.pool, release); err != nil {
		s.writeError(w, http.StatusInternalServerError, "failed to store release: "+err.Error())
		return
	}

	s.writeJSON(w, http.StatusCreated, map[string]string{
		"status": "ingested",
		"digest": report.Digest,
	})
}

// GET /api/releases?page=1&limit=20
func (s *Server) handleListReleases(w http.ResponseWriter, r *http.Request) {
	limit := queryInt(r, "limit", 20)
	page := queryInt(r, "page", 1)
	if limit > 100 {
		limit = 100
	}
	offset := (page - 1) * limit

	releases, total, err := db.ListReleases(r.Context(), s.pool, limit, offset)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	s.writeJSON(w, http.StatusOK, map[string]any{
		"releases": releases,
		"total":    total,
		"page":     page,
		"limit":    limit,
		"pages":    (total + limit - 1) / limit,
	})
}

// GET /api/releases/{digest}
func (s *Server) handleGetRelease(w http.ResponseWriter, r *http.Request) {
	digest := r.PathValue("digest")
	release, err := db.GetReleaseByDigest(r.Context(), s.pool, digest)
	if err != nil {
		s.writeError(w, http.StatusNotFound, "release not found")
		return
	}
	s.writeJSON(w, http.StatusOK, release)
}

// GET /api/stats
func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	summary, err := db.GetSummary(r.Context(), s.pool)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.writeJSON(w, http.StatusOK, summary)
}

// GET /api/stats/cve-trend?days=30
func (s *Server) handleCVETrend(w http.ResponseWriter, r *http.Request) {
	days := queryInt(r, "days", 30)
	if days > 365 {
		days = 365
	}
	points, err := db.GetCVETrend(r.Context(), s.pool, days)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"days":   days,
		"points": points,
	})
}

// ── Helpers ───────────────────────────────────────────────────────────────────

func (s *Server) writeJSON(w http.ResponseWriter, status int, v any) {
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func (s *Server) writeError(w http.ResponseWriter, status int, msg string) {
	s.writeJSON(w, status, map[string]string{"error": msg})
}

func (s *Server) isAllowedUser(login string) bool {
	if len(s.allowedUsers) == 0 || strings.TrimSpace(login) == "" {
		return false
	}
	return s.allowedUsers[strings.ToLower(strings.TrimSpace(login))]
}

func randomToken(size int) (string, error) {
	data := make([]byte, size)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func canonicalOrigin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u == nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("must be an absolute http(s) origin without path, query, or fragment")
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host), nil
}

func queryInt(r *http.Request, key string, def int) int {
	v := r.URL.Query().Get(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return def
	}
	return n
}
