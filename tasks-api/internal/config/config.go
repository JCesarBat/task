// Package config carga y valida la configuración de tasks-api desde variables de entorno.
package config

import (
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Config es la configuración validada.
type Config struct {
	Env                 string
	Port                int
	DatabaseURL         string
	MigrateOnStart      bool
	PublicWebURL        string
	GoogleClientID      string
	GoogleClientSecret  string
	GoogleRedirectURL   string
	AccessTokenSecret   []byte
	AccessTokenTTL      time.Duration
	RefreshTokenTTL     time.Duration
	SessionMaxAge       time.Duration
	AllowedEmailDomains []string
	CookiePath          string
	CookieSecure        bool
	DevLoginEnabled     bool
	EnableSwagger       bool
}

// Problem describe una variable ausente o inválida. Nunca contiene el valor.
type Problem struct {
	Var    string
	Reason string
}

// GoogleConfigured indica si las tres variables de Google están presentes.
func (c Config) GoogleConfigured() bool {
	return c.GoogleClientID != "" && c.GoogleClientSecret != "" && c.GoogleRedirectURL != ""
}

// SwaggerEnabled indica si se registra la ruta de documentación (nunca en production).
func (c Config) SwaggerEnabled() bool { return c.EnableSwagger && c.Env != "production" }

// Load lee la configuración con getenv (normalmente os.Getenv) y devuelve los problemas encontrados.
func Load(getenv func(string) string) (Config, []Problem) {
	var probs []Problem
	bad := func(name, reason string) { probs = append(probs, Problem{Var: name, Reason: reason}) }
	get := func(name, def string) string {
		if v := strings.TrimSpace(getenv(name)); v != "" {
			return v
		}
		return def
	}
	boolVar := func(name string, def bool) bool {
		v := get(name, "")
		if v == "" {
			return def
		}
		b, err := strconv.ParseBool(v)
		if err != nil {
			bad(name, "debe ser true o false")
			return def
		}
		return b
	}
	durVar := func(name, def string) time.Duration {
		d, err := time.ParseDuration(get(name, def))
		if err != nil || d <= 0 {
			bad(name, "debe ser una duración positiva (p. ej. 15m, 720h)")
			return 0
		}
		return d
	}

	var c Config
	c.Env = get("APP_ENV", "development")
	switch c.Env {
	case "development", "test", "staging", "production":
	default:
		bad("APP_ENV", "debe ser development, test, staging o production")
	}
	port, err := strconv.Atoi(get("APP_PORT", "8040"))
	if err != nil || port < 1 || port > 65535 {
		bad("APP_PORT", "debe ser un puerto válido")
	}
	c.Port = port

	c.DatabaseURL = get("DATABASE_URL", "")
	if c.DatabaseURL == "" {
		bad("DATABASE_URL", "obligatoria")
	}
	c.MigrateOnStart = boolVar("MIGRATE_ON_START", true)

	c.PublicWebURL = strings.TrimRight(get("PUBLIC_WEB_URL", ""), "/")
	if c.PublicWebURL == "" {
		bad("PUBLIC_WEB_URL", "obligatoria")
	} else if !absoluteHTTPURL(c.PublicWebURL, true) {
		bad("PUBLIC_WEB_URL", "debe ser un origen http(s) absoluto sin ruta")
	}

	c.DevLoginEnabled = boolVar("DEV_LOGIN_ENABLED", false)
	if c.DevLoginEnabled && c.Env != "development" && c.Env != "test" {
		bad("DEV_LOGIN_ENABLED", "solo se permite con APP_ENV development o test")
	}

	c.GoogleClientID = get("GOOGLE_CLIENT_ID", "")
	c.GoogleClientSecret = get("GOOGLE_CLIENT_SECRET", "")
	c.GoogleRedirectURL = get("GOOGLE_REDIRECT_URL", "")
	anyGoogle := c.GoogleClientID != "" || c.GoogleClientSecret != "" || c.GoogleRedirectURL != ""
	if !c.DevLoginEnabled || anyGoogle {
		for _, v := range []struct{ name, val string }{
			{"GOOGLE_CLIENT_ID", c.GoogleClientID},
			{"GOOGLE_CLIENT_SECRET", c.GoogleClientSecret},
			{"GOOGLE_REDIRECT_URL", c.GoogleRedirectURL},
		} {
			if v.val == "" {
				bad(v.name, "obligatoria")
			}
		}
	}
	if c.GoogleRedirectURL != "" && !absoluteHTTPURL(c.GoogleRedirectURL, false) {
		bad("GOOGLE_REDIRECT_URL", "debe ser una URL http(s) absoluta")
	}

	secret := getenv("ACCESS_TOKEN_SECRET")
	if secret == "" {
		bad("ACCESS_TOKEN_SECRET", "obligatoria")
	} else if len(secret) < 32 {
		bad("ACCESS_TOKEN_SECRET", "debe tener al menos 32 bytes")
	}
	c.AccessTokenSecret = []byte(secret)
	c.AccessTokenTTL = durVar("ACCESS_TOKEN_TTL", "15m")
	c.RefreshTokenTTL = durVar("REFRESH_TOKEN_TTL", "720h")
	c.SessionMaxAge = durVar("SESSION_MAX_AGE", "2160h")

	for _, d := range strings.Split(get("ALLOWED_EMAIL_DOMAINS", ""), ",") {
		if d = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(d), "@"))); d != "" {
			c.AllowedEmailDomains = append(c.AllowedEmailDomains, d)
		}
	}

	c.CookiePath = strings.TrimRight(get("COOKIE_PATH", "/api/v1/auth"), "/")
	if !strings.HasPrefix(c.CookiePath, "/") || strings.ContainsAny(c.CookiePath, "; \t\r\n") {
		bad("COOKIE_PATH", "debe ser una ruta que empiece por /")
	}
	c.CookieSecure = boolVar("COOKIE_SECURE", true)
	if !c.CookieSecure && c.Env != "development" && c.Env != "test" {
		bad("COOKIE_SECURE", "solo puede ser false con APP_ENV development o test")
	}
	c.EnableSwagger = boolVar("ENABLE_SWAGGER", false)
	return c, probs
}

func absoluteHTTPURL(raw string, originOnly bool) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return false
	}
	if originOnly && (u.Path != "" || u.RawQuery != "" || u.Fragment != "") {
		return false
	}
	return true
}
