package controller

import (
	"testing"

	"github.com/speedygo-app2/tasks-api/internal/repository"
)

func TestSafeReturnTo(t *testing.T) {
	cases := map[string]string{
		"/p/1?x=2":           "/p/1?x=2",
		"/":                  "/",
		"":                   "/",
		"//evil.com":         "/",
		"https://evil.com":   "/",
		`/\evil.com`:         "/",
		"javascript:alert()": "/",
		"/\t/evil.com":       "/",
		"/a\r\nSet-Cookie:x": "/",
	}
	for in, want := range cases {
		if got := SafeReturnTo(in); got != want {
			t.Errorf("SafeReturnTo(%q) = %q, se esperaba %q", in, got, want)
		}
	}
}

func TestPositionAfter(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	if p, r := repository.PositionAfter(nil, nil); p != 1000 || r {
		t.Fatal("vacío")
	}
	if p, _ := repository.PositionAfter(nil, f(1000)); p != 0 {
		t.Fatal("primera")
	}
	if p, _ := repository.PositionAfter(f(1000), nil); p != 2000 {
		t.Fatal("última")
	}
	if p, _ := repository.PositionAfter(f(1000), f(2000)); p != 1500 {
		t.Fatal("medio")
	}
	if _, r := repository.PositionAfter(f(1), f(1+5e-7)); !r {
		t.Fatal("hueco < 1e-6 debe renumerar")
	}
}

func TestEmailHelpers(t *testing.T) {
	if v, err := normalizeEmail("  Ana@Example.COM "); err != nil || v != "ana@example.com" {
		t.Fatalf("normalizeEmail: %q %v", v, err)
	}
	for _, bad := range []string{"", "ana", "@example.com", "ana@", "a b@example.com", "ana@localhost", "a@b@c.com"} {
		if _, err := normalizeEmail(bad); err == nil {
			t.Errorf("aceptado: %q", bad)
		}
	}
	s := &Service{cfg: Config{AllowedDomains: []string{"speedygo.com.ve"}}}
	if !s.domainAllowed("x@SPEEDYGO.com.ve") || s.domainAllowed("x@evil.com") || s.domainAllowed("x@sub.speedygo.com.ve") {
		t.Fatal("domainAllowed")
	}
}
