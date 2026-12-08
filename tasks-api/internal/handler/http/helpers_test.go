package httphandler_test

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/speedygo-app2/tasks-api/internal/auth"
	"github.com/speedygo-app2/tasks-api/internal/controller"
	httphandler "github.com/speedygo-app2/tasks-api/internal/handler/http"
	"github.com/speedygo-app2/tasks-api/internal/model"
	"github.com/speedygo-app2/tasks-api/internal/repository/memory"
)

const (
	webURL       = "https://tareas.example.com"
	clientID     = "test-client"
	clientSecret = "test-secret"
	redirectURL  = webURL + "/api/v1/auth/google/callback"
)

var b64 = base64.RawURLEncoding

// ---- reloj ----

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// ---- Google falso ----

var (
	rsaOnce sync.Once
	rsaKey  *rsa.PrivateKey
)

type grant struct {
	challenge     string
	nonce         string
	sub           string
	email         string
	emailVerified bool
}

type fakeGoogle struct {
	t      *testing.T
	clock  *clock
	srv    *httptest.Server
	mu     sync.Mutex
	grants map[string]grant
}

func newFakeGoogle(t *testing.T, clk *clock) *fakeGoogle {
	rsaOnce.Do(func() {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
		rsaKey = k
	})
	fg := &fakeGoogle{t: t, clock: clk, grants: map[string]grant{}}
	fg.srv = httptest.NewServer(http.HandlerFunc(fg.serve))
	t.Cleanup(fg.srv.Close)
	return fg
}

func (fg *fakeGoogle) grant(code string, g grant) {
	fg.mu.Lock()
	fg.grants[code] = g
	fg.mu.Unlock()
}

func (fg *fakeGoogle) serve(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/certs":
		w.Header().Set("Cache-Control", "public, max-age=21600")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []auth.JWK{auth.PublicJWK("kid-1", &rsaKey.PublicKey)}})
	case "/token":
		if err := r.ParseForm(); err != nil || r.Method != http.MethodPost {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		f := r.PostForm
		fg.mu.Lock()
		g, ok := fg.grants[f.Get("code")]
		delete(fg.grants, f.Get("code"))
		fg.mu.Unlock()
		if !ok || f.Get("client_id") != clientID || f.Get("client_secret") != clientSecret ||
			f.Get("grant_type") != "authorization_code" || f.Get("redirect_uri") != redirectURL ||
			auth.PKCEChallengeS256(f.Get("code_verifier")) != g.challenge {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
		now := fg.clock.Now()
		hb, _ := json.Marshal(map[string]any{"alg": "RS256", "kid": "kid-1", "typ": "JWT"})
		pb, _ := json.Marshal(map[string]any{
			"iss": "https://accounts.google.com", "aud": clientID, "sub": g.sub, "email": g.email,
			"email_verified": g.emailVerified, "nonce": g.nonce, "name": "Usuaria Google",
			"picture": "https://lh3.googleusercontent.com/a/x", "iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
		})
		input := b64.EncodeToString(hb) + "." + b64.EncodeToString(pb)
		sum := sha256.Sum256([]byte(input))
		sig, _ := rsa.SignPKCS1v15(rand.Reader, rsaKey, crypto.SHA256, sum[:])
		_ = json.NewEncoder(w).Encode(map[string]any{"id_token": input + "." + b64.EncodeToString(sig), "token_type": "Bearer"})
	default:
		http.NotFound(w, r)
	}
}

// ---- entorno ----

type env struct {
	t      *testing.T
	clock  *clock
	repo   *memory.Repo
	svc    *controller.Service
	h      http.Handler
	google *fakeGoogle
	cfg    controller.Config
}

func newEnv(t *testing.T, mods ...func(*controller.Config)) *env {
	t.Helper()
	clk := &clock{t: time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)}
	fg := newFakeGoogle(t, clk)
	gc := auth.NewGoogleClient(clientID, clientSecret, redirectURL)
	gc.AuthURL = "https://accounts.google.test/o/oauth2/v2/auth"
	gc.TokenURL = fg.srv.URL + "/token"
	gc.HTTP = fg.srv.Client()
	gc.Now = clk.Now
	gc.Keys = auth.NewJWKSCache(fg.srv.URL+"/certs", fg.srv.Client())
	gc.Keys.Now = clk.Now
	cfg := controller.Config{
		AccessSecret: []byte(strings.Repeat("0123456789abcdef", 3)), AccessTTL: 15 * time.Minute,
		RefreshTTL: 720 * time.Hour, SessionMaxAge: 2160 * time.Hour, PublicWebURL: webURL, DevLoginEnabled: true,
	}
	for _, m := range mods {
		m(&cfg)
	}
	repo := memory.New()
	svc := controller.New(repo, gc, cfg, nil)
	svc.Now = clk.Now
	h := httphandler.New(svc, nil, httphandler.Options{CookiePath: "/api/v1/auth", CookieSecure: true, RefreshTTL: cfg.RefreshTTL})
	return &env{t: t, clock: clk, repo: repo, svc: svc, h: h, google: fg, cfg: cfg}
}

type opt func(*http.Request)

func withCookie(c *http.Cookie) opt { return func(r *http.Request) { r.AddCookie(c) } }
func withCSRF() opt                 { return func(r *http.Request) { r.Header.Set("X-Requested-With", "speedytasks") } }

func (e *env) call(method, path, token string, body any, opts ...opt) *httptest.ResponseRecorder {
	e.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	case []byte:
		rd = bytes.NewReader(b)
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			e.t.Fatal(err)
		}
		rd = bytes.NewReader(raw)
	}
	r := httptest.NewRequest(method, path, rd)
	if rd != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	for _, o := range opts {
		o(r)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, r)
	return rec
}

func cookieFrom(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func decodeAs[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("respuesta no es JSON (%d): %v: %s", rec.Code, err, rec.Body.String())
	}
	return v
}

func expect(t *testing.T, rec *httptest.ResponseRecorder, status int) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("estado %d, se esperaba %d: %s", rec.Code, status, rec.Body.String())
	}
}

func expectProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	expect(t, rec, status)
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/problem+json") {
		t.Fatalf("content-type %q", ct)
	}
	p := decodeAs[map[string]any](t, rec)
	if p["code"] != code || p["title"] == "" || int(p["status"].(float64)) != status {
		t.Fatalf("problema inesperado: %v", p)
	}
}

// ---- usuarios y datos ----

type user struct {
	id      string
	email   string
	token   string
	refresh *http.Cookie
}

func (e *env) login(email string) user {
	e.t.Helper()
	rec := e.call("POST", "/v1/auth/dev-login", "", map[string]string{"email": email, "name": strings.Split(email, "@")[0]})
	expect(e.t, rec, http.StatusOK)
	resp := decodeAs[controller.TokenResponse](e.t, rec)
	c := cookieFrom(rec, "st_refresh")
	if c == nil || resp.AccessToken == "" || resp.TokenType != "Bearer" || resp.ExpiresIn != 900 {
		e.t.Fatalf("dev-login incompleto: %+v", resp)
	}
	return user{id: resp.User.ID, email: resp.User.Email, token: resp.AccessToken, refresh: c}
}

func (e *env) workspace(u user, name string) string {
	e.t.Helper()
	rec := e.call("POST", "/v1/workspaces", u.token, map[string]string{"name": name})
	expect(e.t, rec, http.StatusCreated)
	return decodeAs[model.WorkspaceDetail](e.t, rec).ID
}

func (e *env) project(u user, wid, key string) controller.Board {
	e.t.Helper()
	rec := e.call("POST", "/v1/workspaces/"+wid+"/projects", u.token, map[string]string{"name": "Proyecto " + key, "key": key})
	expect(e.t, rec, http.StatusCreated)
	pid := decodeAs[model.Project](e.t, rec).ID
	rec = e.call("GET", "/v1/projects/"+pid, u.token, nil)
	expect(e.t, rec, http.StatusOK)
	return decodeAs[controller.Board](e.t, rec)
}

func (e *env) label(u user, pid, name string) model.Label {
	e.t.Helper()
	rec := e.call("POST", "/v1/projects/"+pid+"/labels", u.token, map[string]string{"name": name, "color": "#10B981"})
	expect(e.t, rec, http.StatusCreated)
	return decodeAs[model.Label](e.t, rec)
}

func (e *env) task(u user, pid string, body map[string]any) model.Task {
	e.t.Helper()
	rec := e.call("POST", "/v1/projects/"+pid+"/tasks", u.token, body)
	expect(e.t, rec, http.StatusCreated)
	return decodeAs[model.Task](e.t, rec)
}

func (e *env) invite(owner user, wid, email, role string) controller.InvitationCreated {
	e.t.Helper()
	rec := e.call("POST", "/v1/workspaces/"+wid+"/invitations", owner.token, map[string]string{"email": email, "role": role})
	expect(e.t, rec, http.StatusCreated)
	return decodeAs[controller.InvitationCreated](e.t, rec)
}

func inviteToken(t *testing.T, inv controller.InvitationCreated) string {
	t.Helper()
	_, tok, ok := strings.Cut(inv.AcceptURL, "#token=")
	if !ok || !strings.HasPrefix(inv.AcceptURL, webURL+"/invite#token=") || len(tok) != 43 {
		t.Fatalf("accept_url inesperada: %s", inv.AcceptURL)
	}
	return tok
}

func (e *env) addMember(owner user, wid string, m user, role string) {
	e.t.Helper()
	tok := inviteToken(e.t, e.invite(owner, wid, m.email, role))
	rec := e.call("POST", "/v1/invitations/accept", m.token, map[string]string{"token": tok})
	expect(e.t, rec, http.StatusOK)
}

func (e *env) listTasks(u user, pid, query string) []model.Task {
	e.t.Helper()
	rec := e.call("GET", "/v1/projects/"+pid+"/tasks?"+query, u.token, nil)
	expect(e.t, rec, http.StatusOK)
	return decodeAs[[]model.Task](e.t, rec)
}

func numbers(ts []model.Task) []int {
	out := make([]int, len(ts))
	for i, t := range ts {
		out[i] = t.Number
	}
	return out
}

func ids(ts []model.Task) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = t.ID
	}
	return out
}

func equal[T comparable](a, b []T) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func parseLocation(t *testing.T, rec *httptest.ResponseRecorder) *url.URL {
	t.Helper()
	if rec.Code != http.StatusFound {
		t.Fatalf("se esperaba 302, estado %d: %s", rec.Code, rec.Body.String())
	}
	u, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	return u
}
