package config

import (
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func base() map[string]string {
	return map[string]string{
		"DATABASE_URL":         "postgres://u:p@db/tasks",
		"PUBLIC_WEB_URL":       "https://tareas.example.com/",
		"GOOGLE_CLIENT_ID":     "id",
		"GOOGLE_CLIENT_SECRET": "secret",
		"GOOGLE_REDIRECT_URL":  "https://tareas.example.com/api/v1/auth/google/callback",
		"ACCESS_TOKEN_SECRET":  strings.Repeat("x", 32),
	}
}

func vars(ps []Problem) string {
	var out []string
	for _, p := range ps {
		out = append(out, p.Var)
	}
	return strings.Join(out, ",")
}

func TestDefaults(t *testing.T) {
	c, probs := Load(env(base()))
	if len(probs) != 0 {
		t.Fatalf("problemas: %v", probs)
	}
	if c.Env != "development" || c.Port != 8040 || !c.MigrateOnStart || c.PublicWebURL != "https://tareas.example.com" ||
		c.AccessTokenTTL != 15*time.Minute || c.RefreshTokenTTL != 720*time.Hour || c.SessionMaxAge != 2160*time.Hour ||
		c.CookiePath != "/api/v1/auth" || !c.CookieSecure || c.DevLoginEnabled || c.SwaggerEnabled() || !c.GoogleConfigured() {
		t.Fatalf("valores por defecto: %+v", c)
	}
}

func TestValidation(t *testing.T) {
	m := base()
	delete(m, "DATABASE_URL")
	delete(m, "GOOGLE_CLIENT_SECRET")
	m["ACCESS_TOKEN_SECRET"] = "corto"
	m["ACCESS_TOKEN_TTL"] = "nada"
	_, probs := Load(env(m))
	got := vars(probs)
	for _, want := range []string{"DATABASE_URL", "GOOGLE_CLIENT_SECRET", "ACCESS_TOKEN_SECRET", "ACCESS_TOKEN_TTL"} {
		if !strings.Contains(got, want) {
			t.Fatalf("falta %s en %s", want, got)
		}
	}
	for _, p := range probs {
		if strings.Contains(p.Reason, "corto") || strings.Contains(p.Reason, "nada") {
			t.Fatal("el motivo no debe incluir el valor")
		}
	}
}

func TestDevLoginRules(t *testing.T) {
	m := base()
	delete(m, "GOOGLE_CLIENT_ID")
	delete(m, "GOOGLE_CLIENT_SECRET")
	delete(m, "GOOGLE_REDIRECT_URL")
	m["DEV_LOGIN_ENABLED"] = "true"
	m["COOKIE_SECURE"] = "false"
	c, probs := Load(env(m))
	if len(probs) != 0 || c.GoogleConfigured() || !c.DevLoginEnabled {
		t.Fatalf("dev-login sin Google en development: %v", probs)
	}
	m["APP_ENV"] = "production"
	m["ENABLE_SWAGGER"] = "true"
	c, probs = Load(env(m))
	got := vars(probs)
	if !strings.Contains(got, "DEV_LOGIN_ENABLED") || !strings.Contains(got, "COOKIE_SECURE") || c.SwaggerEnabled() {
		t.Fatalf("production: %s", got)
	}
}
