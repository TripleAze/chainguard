// Dashboard backend server
package main

import (
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"strings"

	"github.com/TripleAze/chainguard/dashboard/backend/api"
	"github.com/TripleAze/chainguard/dashboard/backend/db"
	"github.com/joho/godotenv"
)

var version = "dev"

func main() {
	_ = godotenv.Load()
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		log.Fatal(err)
	}

	pool, err := db.Connect(cfg.databaseURL)
	if err != nil {
		log.Fatalf("failed to connect to database: %v", err)
	}
	defer pool.Close()

	if !cfg.skipMigrations {
		if err := db.Migrate(pool, "db/migrations"); err != nil {
			log.Fatalf("migration failed: %v", err)
		}
	}

	srv, err := api.NewServer(pool, api.ServerConfig{
		IngestKey:          cfg.ingestKey,
		Version:            version,
		GitHubClientID:     cfg.githubClientID,
		GitHubClientSecret: cfg.githubClientSecret,
		CallbackURL:        cfg.callbackURL,
		SessionKey:         cfg.sessionKey,
		AllowedUsers:       cfg.allowedUsers,
		FrontendURL:        cfg.frontendURL,
		SessionDomain:      cfg.sessionDomain,
		SecureCookies:      cfg.secureCookies,
		Production:         cfg.production,
	})
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("ChainGuard dashboard backend v%s — listening on :%s", version, cfg.port)
	if err := srv.Listen(":" + cfg.port); err != nil {
		log.Fatalf("server error: %v", err)
	}
}

type appConfig struct {
	databaseURL        string
	ingestKey          string
	githubClientID     string
	githubClientSecret string
	callbackURL        string
	sessionKey         string
	allowedUsers       []string
	frontendURL        string
	sessionDomain      string
	secureCookies      bool
	production         bool
	skipMigrations     bool
	port               string
}

func loadConfig(getenv func(string) string) (appConfig, error) {
	var cfg appConfig
	appEnv := strings.ToLower(strings.TrimSpace(getenv("APP_ENV")))
	switch appEnv {
	case "development":
	case "production":
		cfg.production = true
	default:
		return cfg, errors.New("APP_ENV must be explicitly set to development or production")
	}

	var err error
	if cfg.databaseURL, err = requiredEnv(getenv, "DATABASE_URL"); err != nil {
		return cfg, err
	}
	if cfg.ingestKey, err = requiredEnv(getenv, "DASHBOARD_INGEST_KEY"); err != nil {
		return cfg, err
	}
	if cfg.sessionKey, err = requiredEnv(getenv, "SESSION_KEY"); err != nil {
		return cfg, err
	}
	if len([]byte(cfg.sessionKey)) < 32 {
		return cfg, errors.New("SESSION_KEY must contain at least 32 bytes")
	}
	cfg.githubClientID = strings.TrimSpace(getenv("GITHUB_CLIENT_ID"))
	cfg.githubClientSecret = strings.TrimSpace(getenv("GITHUB_CLIENT_SECRET"))
	cfg.callbackURL = strings.TrimSpace(getenv("GITHUB_CALLBACK_URL"))
	cfg.frontendURL = strings.TrimSpace(getenv("FRONTEND_URL"))
	if !cfg.production {
		if cfg.callbackURL == "" {
			cfg.callbackURL = "http://localhost:8080/api/auth/callback"
		}
		if cfg.frontendURL == "" {
			cfg.frontendURL = "http://localhost:3000"
		}
	}
	cfg.sessionDomain = strings.TrimSpace(getenv("SESSION_DOMAIN"))
	cfg.secureCookies = strings.EqualFold(strings.TrimSpace(getenv("SECURE_COOKIES")), "true")
	cfg.allowedUsers = parseAllowedUsers(getenv("GITHUB_ALLOWED_USERS"))
	cfg.skipMigrations = strings.EqualFold(strings.TrimSpace(getenv("SKIP_MIGRATIONS")), "true")
	cfg.port = strings.TrimSpace(getenv("PORT"))
	if cfg.port == "" {
		cfg.port = "8080"
	}

	if cfg.production {
		if cfg.githubClientID == "" || cfg.githubClientSecret == "" {
			return cfg, errors.New("GITHUB_CLIENT_ID and GITHUB_CLIENT_SECRET are required in production")
		}
		if len(cfg.allowedUsers) == 0 {
			return cfg, errors.New("GITHUB_ALLOWED_USERS must contain at least one login in production")
		}
		if !cfg.secureCookies {
			return cfg, errors.New("SECURE_COOKIES=true is required in production")
		}
		if err := requireHTTPSURL("GITHUB_CALLBACK_URL", cfg.callbackURL); err != nil {
			return cfg, err
		}
		if err := requireHTTPSURL("FRONTEND_URL", cfg.frontendURL); err != nil {
			return cfg, err
		}
	}
	return cfg, nil
}

func requiredEnv(getenv func(string) string, key string) (string, error) {
	value := strings.TrimSpace(getenv(key))
	if value == "" {
		return "", fmt.Errorf("required environment variable %s is not set", key)
	}
	return value, nil
}

func parseAllowedUsers(raw string) []string {
	var users []string
	for _, user := range strings.Split(raw, ",") {
		if user = strings.ToLower(strings.TrimSpace(user)); user != "" {
			users = append(users, user)
		}
	}
	return users
}

func requireHTTPSURL(name, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u == nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return fmt.Errorf("%s must be an absolute HTTPS URL", name)
	}
	return nil
}
