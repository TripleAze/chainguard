package main

import (
	"strings"
	"testing"
)

func TestLoadConfigRequiresExplicitEnvironmentAndSecrets(t *testing.T) {
	base := map[string]string{
		"APP_ENV": "development", "DATABASE_URL": "postgres://test", "DASHBOARD_INGEST_KEY": "test-key",
		"SESSION_KEY": strings.Repeat("x", 32),
	}
	get := func(values map[string]string) func(string) string {
		return func(key string) string { return values[key] }
	}
	if _, err := loadConfig(get(map[string]string{})); err == nil {
		t.Fatal("missing APP_ENV was accepted")
	}
	for _, key := range []string{"DATABASE_URL", "DASHBOARD_INGEST_KEY", "SESSION_KEY"} {
		values := map[string]string{}
		for k, v := range base {
			values[k] = v
		}
		delete(values, key)
		if _, err := loadConfig(get(values)); err == nil {
			t.Errorf("missing %s was accepted", key)
		}
	}
	values := map[string]string{}
	for k, v := range base {
		values[k] = v
	}
	values["SESSION_KEY"] = "short"
	if _, err := loadConfig(get(values)); err == nil {
		t.Fatal("weak SESSION_KEY was accepted")
	}
}

func TestLoadConfigEnforcesProductionAuthorizationAndHTTPS(t *testing.T) {
	base := map[string]string{
		"APP_ENV": "production", "DATABASE_URL": "postgres://test", "DASHBOARD_INGEST_KEY": "test-key",
		"SESSION_KEY": strings.Repeat("x", 32), "GITHUB_CLIENT_ID": "client", "GITHUB_CLIENT_SECRET": "secret",
		"GITHUB_CALLBACK_URL": "https://dashboard.example/api/auth/callback", "FRONTEND_URL": "https://dashboard.example",
		"SECURE_COOKIES": "true", "GITHUB_ALLOWED_USERS": " Alice,BOB ",
	}
	get := func(values map[string]string) func(string) string {
		return func(key string) string { return values[key] }
	}
	cfg, err := loadConfig(get(base))
	if err != nil {
		t.Fatalf("valid production config rejected: %v", err)
	}
	if len(cfg.allowedUsers) != 2 || cfg.allowedUsers[0] != "alice" || cfg.allowedUsers[1] != "bob" {
		t.Fatalf("allowed users were not normalized: %#v", cfg.allowedUsers)
	}
	for key, value := range map[string]string{
		"GITHUB_ALLOWED_USERS": "", "SECURE_COOKIES": "false",
		"FRONTEND_URL": "http://dashboard.example", "GITHUB_CALLBACK_URL": "http://dashboard.example/callback",
	} {
		values := map[string]string{}
		for k, v := range base {
			values[k] = v
		}
		values[key] = value
		if _, err := loadConfig(get(values)); err == nil {
			t.Errorf("unsafe production %s was accepted", key)
		}
	}
}

func TestParseAllowedUsersNormalizesAndDropsEmptyEntries(t *testing.T) {
	got := parseAllowedUsers(" Alice, ,BOB ")
	if len(got) != 2 || got[0] != "alice" || got[1] != "bob" {
		t.Fatalf("unexpected normalized users: %#v", got)
	}
}
