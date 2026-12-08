package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var (
	keyOnce      sync.Once
	testKey      *rsa.PrivateKey
	otherTestKey *rsa.PrivateKey
)

func keys(t *testing.T) (*rsa.PrivateKey, *rsa.PrivateKey) {
	t.Helper()
	keyOnce.Do(func() {
		var err error
		if testKey, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			panic(err)
		}
		if otherTestKey, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			panic(err)
		}
	})
	return testKey, otherTestKey
}

func signRS256(t *testing.T, key *rsa.PrivateKey, header, claims map[string]any) string {
	t.Helper()
	hb, _ := json.Marshal(header)
	pb, _ := json.Marshal(claims)
	input := b64.EncodeToString(hb) + "." + b64.EncodeToString(pb)
	sum := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return input + "." + b64.EncodeToString(sig)
}

type staticKeys map[string]*rsa.PublicKey

func (s staticKeys) Key(_ context.Context, kid string) (*rsa.PublicKey, error) {
	if k := s[kid]; k != nil {
		return k, nil
	}
	return nil, ErrIDToken
}

func TestVerifyIDToken(t *testing.T) {
	key, other := keys(t)
	now := time.Unix(1_800_000_000, 0)
	ks := staticKeys{"k1": &key.PublicKey}
	base := func() map[string]any {
		return map[string]any{
			"iss": "https://accounts.google.com", "aud": "client-1", "sub": "1234567890",
			"exp": now.Add(time.Hour).Unix(), "iat": now.Unix(), "nonce": "n-1",
			"email": "ana@example.com", "email_verified": true, "name": "Ana", "picture": "https://x/y.png",
		}
	}
	hdr := map[string]any{"alg": "RS256", "kid": "k1", "typ": "JWT"}
	cases := []struct {
		name   string
		key    *rsa.PrivateKey
		header map[string]any
		mutate func(map[string]any)
		ok     bool
	}{
		{"válido", key, hdr, func(map[string]any) {}, true},
		{"iss sin https", key, hdr, func(c map[string]any) { c["iss"] = "accounts.google.com" }, true},
		{"aud en lista", key, hdr, func(c map[string]any) { c["aud"] = []string{"otro", "client-1"} }, true},
		{"aud erróneo", key, hdr, func(c map[string]any) { c["aud"] = "otro-cliente" }, false},
		{"iss erróneo", key, hdr, func(c map[string]any) { c["iss"] = "https://evil.example.com" }, false},
		{"nonce erróneo", key, hdr, func(c map[string]any) { c["nonce"] = "otro" }, false},
		{"sin nonce", key, hdr, func(c map[string]any) { delete(c, "nonce") }, false},
		{"exp dentro del skew", key, hdr, func(c map[string]any) { c["exp"] = now.Add(-30 * time.Second).Unix() }, true},
		{"caducado", key, hdr, func(c map[string]any) { c["exp"] = now.Add(-2 * time.Minute).Unix() }, false},
		{"firma de otra llave", other, hdr, func(map[string]any) {}, false},
		{"kid desconocido", key, map[string]any{"alg": "RS256", "kid": "k2"}, func(map[string]any) {}, false},
		{"alg none", key, map[string]any{"alg": "none", "kid": "k1"}, func(map[string]any) {}, false},
		{"alg HS256", key, map[string]any{"alg": "HS256", "kid": "k1"}, func(map[string]any) {}, false},
		{"email no verificado", key, hdr, func(c map[string]any) { c["email_verified"] = false }, false},
		{"email_verified como texto", key, hdr, func(c map[string]any) { c["email_verified"] = "true" }, true},
		{"sin sub", key, hdr, func(c map[string]any) { delete(c, "sub") }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := base()
			tc.mutate(c)
			raw := signRS256(t, tc.key, tc.header, c)
			id, err := VerifyIDToken(context.Background(), raw, ks, "client-1", "n-1", now)
			if tc.ok {
				if err != nil {
					t.Fatalf("se esperaba válido: %v", err)
				}
				if id.Subject != "1234567890" || id.Email != "ana@example.com" || id.Name != "Ana" {
					t.Fatalf("identidad inesperada: %+v", id)
				}
			} else if !errors.Is(err, ErrIDToken) {
				t.Fatalf("se esperaba ErrIDToken, got %v", err)
			}
		})
	}
	// Firma alterada.
	raw := signRS256(t, key, hdr, base())
	parts := strings.Split(raw, ".")
	c := base()
	c["sub"] = "otro"
	pb, _ := json.Marshal(c)
	forged := parts[0] + "." + b64.EncodeToString(pb) + "." + parts[2]
	if _, err := VerifyIDToken(context.Background(), forged, ks, "client-1", "n-1", now); err == nil {
		t.Fatal("payload alterado aceptado")
	}
}

func TestAccessToken(t *testing.T) {
	secret := []byte(strings.Repeat("s", 32))
	now := time.Unix(1_800_000_000, 0)
	c := AccessClaims{Issuer: AccessIssuer, Subject: "u1", SessionID: "s1", IssuedAt: now.Unix(), ExpiresAt: now.Add(15 * time.Minute).Unix()}
	tok, err := SignAccess(secret, c)
	if err != nil {
		t.Fatal(err)
	}
	got, err := VerifyAccess(secret, tok, now)
	if err != nil || got != c {
		t.Fatalf("roundtrip: %v %+v", err, got)
	}
	if _, err := VerifyAccess(secret, tok, now.Add(15*time.Minute+20*time.Second)); err != nil {
		t.Fatal("dentro del skew de 30 s debe aceptarse")
	}
	if _, err := VerifyAccess(secret, tok, now.Add(16*time.Minute)); err == nil {
		t.Fatal("caducado aceptado")
	}
	if _, err := VerifyAccess([]byte(strings.Repeat("x", 32)), tok, now); err == nil {
		t.Fatal("otra llave aceptada")
	}
	parts := strings.Split(tok, ".")
	none := b64.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`)) + "." + parts[1] + "."
	if _, err := VerifyAccess(secret, none, now); err == nil {
		t.Fatal("alg none aceptado")
	}
	hs512 := b64.EncodeToString([]byte(`{"alg":"HS512","typ":"JWT"}`)) + "." + parts[1] + "." + parts[2]
	if _, err := VerifyAccess(secret, hs512, now); err == nil {
		t.Fatal("alg distinto aceptado")
	}
	bad := c
	bad.Issuer = "otro"
	tok2, _ := SignAccess(secret, bad)
	if _, err := VerifyAccess(secret, tok2, now); err == nil {
		t.Fatal("iss distinto aceptado")
	}
}

func TestRefreshToken(t *testing.T) {
	sid := "0f8fad5b-d9cb-469f-a165-70867728950e"
	tok, hash := NewRefreshToken(sid)
	if !strings.HasPrefix(tok, "str_0f8fad5bd9cb469fa16570867728950e.") || len(tok) != 4+32+1+43 {
		t.Fatalf("formato inesperado: %d", len(tok))
	}
	if string(hash) != string(SHA256(tok)) {
		t.Fatal("hash incorrecto")
	}
	got, ok := ParseRefreshToken(tok)
	if !ok || got != sid {
		t.Fatalf("parse: %v %s", ok, got)
	}
	for _, bad := range []string{"", "str_x", strings.Replace(tok, "str_", "stx_", 1), tok + "a", strings.Replace(tok, ".", "-", 1)} {
		if _, ok := ParseRefreshToken(bad); ok {
			t.Fatalf("aceptado: %q", bad)
		}
	}
}

func TestSigner(t *testing.T) {
	s := NewSigner(DeriveKey([]byte(strings.Repeat("k", 32)), "label-a"))
	other := NewSigner(DeriveKey([]byte(strings.Repeat("k", 32)), "label-b"))
	v, err := s.Encode(map[string]string{"state": "abc"})
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]string
	if err := s.Decode(v, &out); err != nil || out["state"] != "abc" {
		t.Fatalf("decode: %v %v", err, out)
	}
	if err := other.Decode(v, &out); err == nil {
		t.Fatal("sub-llave distinta aceptada")
	}
	data, sig, _ := strings.Cut(v, ".")
	tampered := b64.EncodeToString([]byte(`{"state":"xyz"}`)) + "." + sig
	if err := s.Decode(tampered, &out); err == nil {
		t.Fatal("valor alterado aceptado")
	}
	if err := s.Decode(data, &out); err == nil {
		t.Fatal("sin firma aceptado")
	}
}

func TestPKCE(t *testing.T) {
	// Vector del RFC 7636, apéndice B.
	if got := PKCEChallengeS256("dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"); got != "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM" {
		t.Fatalf("challenge: %s", got)
	}
	if len(RandomToken(32)) != 43 {
		t.Fatal("RandomToken(32) debe tener 43 caracteres")
	}
}

func TestJWKSCache(t *testing.T) {
	key, other := keys(t)
	var hits atomic.Int32
	var mu sync.Mutex
	set := []JWK{PublicJWK("k1", &key.PublicKey)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Cache-Control", "public, max-age=60, must-revalidate")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": set})
	}))
	defer srv.Close()
	now := time.Unix(1_800_000_000, 0)
	c := NewJWKSCache(srv.URL, srv.Client())
	c.Now = func() time.Time { return now }
	ctx := context.Background()

	if k, err := c.Key(ctx, "k1"); err != nil || k.N.Cmp(key.N) != 0 {
		t.Fatalf("k1: %v", err)
	}
	if _, err := c.Key(ctx, "k1"); err != nil || hits.Load() != 1 {
		t.Fatalf("debe usar caché: hits=%d", hits.Load())
	}
	// kid desconocido justo después: no se recarga (antiabuso) y falla.
	if _, err := c.Key(ctx, "k2"); err == nil || hits.Load() != 1 {
		t.Fatalf("kid desconocido: hits=%d", hits.Load())
	}
	// Rotación de llaves: tras 10 s un kid desconocido provoca recarga.
	mu.Lock()
	set = append(set, PublicJWK("k2", &other.PublicKey))
	mu.Unlock()
	now = now.Add(11 * time.Second)
	if _, err := c.Key(ctx, "k2"); err != nil || hits.Load() != 2 {
		t.Fatalf("recarga por kid: %v hits=%d", err, hits.Load())
	}
	// max-age=60 es menor que el mínimo de 5 min: sigue en caché a los 4 min.
	now = now.Add(4 * time.Minute)
	if _, err := c.Key(ctx, "k1"); err != nil || hits.Load() != 2 {
		t.Fatalf("mínimo 5 min: hits=%d", hits.Load())
	}
	now = now.Add(2 * time.Minute)
	if _, err := c.Key(ctx, "k1"); err != nil || hits.Load() != 3 {
		t.Fatalf("caducidad de caché: hits=%d", hits.Load())
	}
	if d := cacheTTL("public, max-age=19000"); d != 19000*time.Second {
		t.Fatalf("max-age: %v", d)
	}
}

func TestGoogleExchange(t *testing.T) {
	key, _ := keys(t)
	now := time.Unix(1_800_000_000, 0)
	var form map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/certs":
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []JWK{PublicJWK("k1", &key.PublicKey)}})
		case "/token":
			_ = r.ParseForm()
			form = map[string]string{}
			for k := range r.PostForm {
				form[k] = r.PostForm.Get(k)
			}
			if form["code"] == "bad" {
				http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
				return
			}
			idt := signRS256(t, key, map[string]any{"alg": "RS256", "kid": "k1"}, map[string]any{
				"iss": "accounts.google.com", "aud": "cid", "sub": "s1", "exp": now.Add(time.Hour).Unix(),
				"nonce": "n1", "email": "a@example.com", "email_verified": true,
			})
			_ = json.NewEncoder(w).Encode(map[string]string{"id_token": idt, "access_token": "x"})
		}
	}))
	defer srv.Close()
	g := NewGoogleClient("cid", "csecret", "https://app/cb")
	g.TokenURL, g.HTTP, g.Now = srv.URL+"/token", srv.Client(), func() time.Time { return now }
	g.Keys = NewJWKSCache(srv.URL+"/certs", srv.Client())
	g.Keys.Now = g.Now

	id, err := g.Exchange(context.Background(), "good", "verifier-1", "n1")
	if err != nil || id.Subject != "s1" {
		t.Fatalf("exchange: %v", err)
	}
	want := map[string]string{"code": "good", "client_id": "cid", "client_secret": "csecret", "redirect_uri": "https://app/cb",
		"grant_type": "authorization_code", "code_verifier": "verifier-1"}
	for k, v := range want {
		if form[k] != v {
			t.Fatalf("form[%s]=%q", k, form[k])
		}
	}
	if _, err := g.Exchange(context.Background(), "bad", "v", "n1"); !errors.Is(err, ErrExchange) {
		t.Fatalf("código malo: %v", err)
	}
	if _, err := g.Exchange(context.Background(), "good", "v", "otro-nonce"); !errors.Is(err, ErrIDToken) {
		t.Fatalf("nonce distinto: %v", err)
	}
	u := g.AuthCodeURL("st", "no", "ch")
	for _, part := range []string{"client_id=cid", "response_type=code", "scope=openid+email+profile", "state=st", "nonce=no",
		"code_challenge=ch", "code_challenge_method=S256", "prompt=select_account", "redirect_uri=https%3A%2F%2Fapp%2Fcb"} {
		if !strings.Contains(u, part) {
			t.Fatalf("falta %s en %s", part, u)
		}
	}
}
