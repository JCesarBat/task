package httphandler_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/speedygo-app2/tasks-api/internal/controller"
	"github.com/speedygo-app2/tasks-api/internal/model"
)

type started struct {
	state, nonce, challenge string
	cookie                  *http.Cookie
}

func (e *env) startLogin(returnTo string) started {
	e.t.Helper()
	rec := e.call("GET", "/v1/auth/google/start?return_to="+url.QueryEscape(returnTo), "", nil)
	loc := parseLocation(e.t, rec)
	q := loc.Query()
	if loc.Host != "accounts.google.test" || q.Get("client_id") != clientID || q.Get("redirect_uri") != redirectURL ||
		q.Get("response_type") != "code" || q.Get("scope") != "openid email profile" ||
		q.Get("code_challenge_method") != "S256" || q.Get("prompt") != "select_account" {
		e.t.Fatalf("URL de autorización inesperada: %s", loc)
	}
	for _, k := range []string{"state", "nonce", "code_challenge"} {
		if len(q.Get(k)) < 43 {
			e.t.Fatalf("%s demasiado corto", k)
		}
	}
	c := cookieFrom(rec, "st_oauth")
	if c == nil || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/api/v1/auth/google" || c.MaxAge != 600 {
		e.t.Fatalf("cookie st_oauth incorrecta: %+v", c)
	}
	return started{state: q.Get("state"), nonce: q.Get("nonce"), challenge: q.Get("code_challenge"), cookie: c}
}

func (e *env) callback(code, state string, c *http.Cookie) (*url.URL, *http.Cookie) {
	e.t.Helper()
	var opts []opt
	if c != nil {
		opts = append(opts, withCookie(c))
	}
	rec := e.call("GET", "/v1/auth/google/callback?code="+url.QueryEscape(code)+"&state="+url.QueryEscape(state), "", nil, opts...)
	loc := parseLocation(e.t, rec)
	if oc := cookieFrom(rec, "st_oauth"); oc == nil || oc.MaxAge >= 0 {
		e.t.Fatalf("la cookie st_oauth debe borrarse: %+v", oc)
	}
	rc := cookieFrom(rec, "st_refresh")
	if rc != nil && rc.Value == "" {
		rc = nil
	}
	return loc, rc
}

func expectLoginError(t *testing.T, loc *url.URL, refresh *http.Cookie, code string) {
	t.Helper()
	if loc.String() != webURL+"/login?error="+code {
		t.Fatalf("redirección %s, se esperaba error=%s", loc, code)
	}
	if refresh != nil {
		t.Fatal("no debe emitirse st_refresh en un error")
	}
}

func TestGoogleLoginFlow(t *testing.T) {
	e := newEnv(t)
	st := e.startLogin("/p/123?tab=board")
	e.google.grant("code-ok", grant{challenge: st.challenge, nonce: st.nonce, sub: "g-1", email: "Ana@Example.com", emailVerified: true})
	loc, rc := e.callback("code-ok", st.state, st.cookie)
	if loc.String() != webURL+"/auth/callback?return_to="+url.QueryEscape("/p/123?tab=board") {
		t.Fatalf("redirección final: %s", loc)
	}
	if rc == nil || !rc.HttpOnly || !rc.Secure || rc.SameSite != http.SameSiteStrictMode || rc.Path != "/api/v1/auth" ||
		rc.MaxAge != int((720*time.Hour).Seconds()) || !strings.HasPrefix(rc.Value, "str_") {
		t.Fatalf("cookie st_refresh incorrecta: %+v", rc)
	}
	rec := e.call("POST", "/v1/auth/refresh", "", nil, withCookie(rc), withCSRF())
	expect(t, rec, http.StatusOK)
	resp := decodeAs[controller.TokenResponse](t, rec)
	if resp.User.Email != "ana@example.com" || resp.User.Name != "Usuaria Google" {
		t.Fatalf("usuario: %+v", resp.User)
	}
	me := decodeAs[model.User](t, e.call("GET", "/v1/me", resp.AccessToken, nil))
	if me.ID != resp.User.ID {
		t.Fatal("/v1/me no coincide")
	}

	// Segundo login del mismo sub: mismo usuario (upsert por google_sub).
	st2 := e.startLogin("/")
	e.google.grant("code-2", grant{challenge: st2.challenge, nonce: st2.nonce, sub: "g-1", email: "ana@example.com", emailVerified: true})
	_, rc2 := e.callback("code-2", st2.state, st2.cookie)
	resp2 := decodeAs[controller.TokenResponse](t, e.call("POST", "/v1/auth/refresh", "", nil, withCookie(rc2), withCSRF()))
	if resp2.User.ID != resp.User.ID {
		t.Fatal("el upsert por google_sub debe reutilizar el usuario")
	}
}

func TestGoogleCallbackErrors(t *testing.T) {
	e := newEnv(t)

	t.Run("state manipulado", func(t *testing.T) {
		st := e.startLogin("/")
		e.google.grant("c1", grant{challenge: st.challenge, nonce: st.nonce, sub: "g", email: "a@example.com", emailVerified: true})
		loc, rc := e.callback("c1", st.state+"x", st.cookie)
		expectLoginError(t, loc, rc, "oauth_state")
	})
	t.Run("cookie alterada", func(t *testing.T) {
		st := e.startLogin("/")
		bad := *st.cookie
		bad.Value = strings.Replace(bad.Value, ".", ".A", 1)
		loc, rc := e.callback("c1", st.state, &bad)
		expectLoginError(t, loc, rc, "oauth_state")
	})
	t.Run("sin cookie", func(t *testing.T) {
		st := e.startLogin("/")
		loc, rc := e.callback("c1", st.state, nil)
		expectLoginError(t, loc, rc, "oauth_state")
	})
	t.Run("state de otro login", func(t *testing.T) {
		a := e.startLogin("/")
		b := e.startLogin("/")
		loc, rc := e.callback("c1", a.state, b.cookie)
		expectLoginError(t, loc, rc, "oauth_state")
	})
	t.Run("cookie caducada", func(t *testing.T) {
		st := e.startLogin("/")
		e.google.grant("c-exp", grant{challenge: st.challenge, nonce: st.nonce, sub: "g", email: "a@example.com", emailVerified: true})
		e.clock.Advance(11 * time.Minute)
		loc, rc := e.callback("c-exp", st.state, st.cookie)
		expectLoginError(t, loc, rc, "oauth_state")
	})
	t.Run("PKCE incorrecto", func(t *testing.T) {
		st := e.startLogin("/")
		e.google.grant("c-pkce", grant{challenge: "otro-challenge", nonce: st.nonce, sub: "g", email: "a@example.com", emailVerified: true})
		loc, rc := e.callback("c-pkce", st.state, st.cookie)
		expectLoginError(t, loc, rc, "oauth_exchange")
	})
	t.Run("nonce distinto", func(t *testing.T) {
		st := e.startLogin("/")
		e.google.grant("c-nonce", grant{challenge: st.challenge, nonce: "otro", sub: "g", email: "a@example.com", emailVerified: true})
		loc, rc := e.callback("c-nonce", st.state, st.cookie)
		expectLoginError(t, loc, rc, "oauth_token")
	})
	t.Run("email no verificado", func(t *testing.T) {
		st := e.startLogin("/")
		e.google.grant("c-unv", grant{challenge: st.challenge, nonce: st.nonce, sub: "g", email: "a@example.com"})
		loc, rc := e.callback("c-unv", st.state, st.cookie)
		expectLoginError(t, loc, rc, "oauth_token")
	})
}

func TestGoogleReturnToIsSanitized(t *testing.T) {
	e := newEnv(t)
	for i, rt := range []string{"//evil.com", "https://evil.com", `/\evil.com`, "javascript:alert(1)", "/\t/evil.com", ""} {
		st := e.startLogin(rt)
		code := "rt-" + string(rune('a'+i))
		e.google.grant(code, grant{challenge: st.challenge, nonce: st.nonce, sub: "g-rt", email: "rt@example.com", emailVerified: true})
		loc, rc := e.callback(code, st.state, st.cookie)
		if loc.String() != webURL+"/auth/callback?return_to=%2F" || rc == nil {
			t.Fatalf("return_to %q → %s", rt, loc)
		}
	}
}

func TestAllowedEmailDomains(t *testing.T) {
	e := newEnv(t, func(c *controller.Config) { c.AllowedDomains = []string{"speedygo.com.ve"} })
	st := e.startLogin("/")
	e.google.grant("c", grant{challenge: st.challenge, nonce: st.nonce, sub: "g", email: "a@gmail.com", emailVerified: true})
	loc, rc := e.callback("c", st.state, st.cookie)
	expectLoginError(t, loc, rc, "domain_not_allowed")

	st = e.startLogin("/")
	e.google.grant("c2", grant{challenge: st.challenge, nonce: st.nonce, sub: "g2", email: "b@SpeedyGo.com.ve", emailVerified: true})
	if _, rc := e.callback("c2", st.state, st.cookie); rc == nil {
		t.Fatal("dominio permitido (sin mayúsculas) rechazado")
	}
	expectProblem(t, e.call("POST", "/v1/auth/dev-login", "", map[string]string{"email": "x@gmail.com"}), http.StatusForbidden, "domain_not_allowed")
}

func refresh(e *env, c *http.Cookie) (*http.Cookie, int) {
	rec := e.call("POST", "/v1/auth/refresh", "", nil, withCookie(c), withCSRF())
	nc := cookieFrom(rec, "st_refresh")
	return nc, rec.Code
}

func TestRefreshRotation(t *testing.T) {
	e := newEnv(t)
	u := e.login("ana@example.com")
	c1, code := refresh(e, u.refresh)
	if code != http.StatusOK || c1 == nil || c1.Value == u.refresh.Value {
		t.Fatalf("rotación: %d %+v", code, c1)
	}
	c2, code := refresh(e, c1)
	if code != http.StatusOK || c2.Value == c1.Value {
		t.Fatal("segunda rotación")
	}
	// El primer refresh token tiene el mismo id de sesión pero otro secreto.
	if u.refresh.Value[:36] != c2.Value[:36] {
		t.Fatal("la sesión debe mantenerse en la rotación")
	}
}

func TestRefreshReuseRevokesSession(t *testing.T) {
	e := newEnv(t)
	u := e.login("ana@example.com")
	expect(t, e.call("GET", "/v1/me", u.token, nil), http.StatusOK)
	c1, code := refresh(e, u.refresh)
	if code != http.StatusOK {
		t.Fatal(code)
	}
	// Reutilizar el token anterior = robo: 401, cookie borrada, sesión revocada.
	rec := e.call("POST", "/v1/auth/refresh", "", nil, withCookie(u.refresh), withCSRF())
	expectProblem(t, rec, http.StatusUnauthorized, "invalid_session")
	if cc := cookieFrom(rec, "st_refresh"); cc == nil || cc.MaxAge >= 0 {
		t.Fatal("la cookie debe borrarse")
	}
	if _, code := refresh(e, c1); code != http.StatusUnauthorized {
		t.Fatalf("el token vigente debe quedar inválido tras la revocación: %d", code)
	}
	expectProblem(t, e.call("GET", "/v1/me", u.token, nil), http.StatusUnauthorized, "unauthorized")
	// Otras sesiones del mismo usuario no se ven afectadas.
	u2 := e.login("ana@example.com")
	if _, code := refresh(e, u2.refresh); code != http.StatusOK {
		t.Fatal("otra sesión afectada")
	}
}

func TestRefreshSlidingAndAbsoluteExpiry(t *testing.T) {
	e := newEnv(t, func(c *controller.Config) { c.RefreshTTL = time.Hour; c.SessionMaxAge = 3 * time.Hour })
	u := e.login("ana@example.com")

	// Deslizante: cada refresh antes de caducar extiende 1 h.
	c := u.refresh
	for i := 0; i < 3; i++ {
		e.clock.Advance(50 * time.Minute)
		nc, code := refresh(e, c)
		if code != http.StatusOK {
			t.Fatalf("refresh %d: %d", i, code)
		}
		c = nc
	}
	// t0+2h30: la sesión caducaría a t0+3h30 pero el tope absoluto es t0+3h.
	e.clock.Advance(29 * time.Minute) // t0+2h59
	nc, code := refresh(e, c)
	if code != http.StatusOK {
		t.Fatalf("antes del tope: %d", code)
	}
	e.clock.Advance(2 * time.Minute) // t0+3h01
	if _, code := refresh(e, nc); code != http.StatusUnauthorized {
		t.Fatalf("tope absoluto no aplicado: %d", code)
	}

	// Sin uso durante más de REFRESH_TOKEN_TTL: caduca.
	u2 := e.login("bea@example.com")
	e.clock.Advance(61 * time.Minute)
	if _, code := refresh(e, u2.refresh); code != http.StatusUnauthorized {
		t.Fatalf("caducidad deslizante no aplicada: %d", code)
	}
}

func TestRefreshAndLogoutRequireCSRFHeader(t *testing.T) {
	e := newEnv(t)
	u := e.login("ana@example.com")
	rec := e.call("POST", "/v1/auth/refresh", "", nil, withCookie(u.refresh))
	expectProblem(t, rec, http.StatusForbidden, "csrf_required")
	if cookieFrom(rec, "st_refresh") != nil {
		t.Fatal("no debe rotar sin cabecera CSRF")
	}
	rec = e.call("POST", "/v1/auth/refresh", "", nil, withCookie(u.refresh), func(r *http.Request) { r.Header.Set("X-Requested-With", "XMLHttpRequest") })
	expectProblem(t, rec, http.StatusForbidden, "csrf_required")
	expectProblem(t, e.call("POST", "/v1/auth/logout", "", nil, withCookie(u.refresh)), http.StatusForbidden, "csrf_required")
	// El token sigue siendo válido (no se consumió).
	if _, code := refresh(e, u.refresh); code != http.StatusOK {
		t.Fatal("el token debía seguir vigente")
	}
	// Sin cookie: 401.
	expectProblem(t, e.call("POST", "/v1/auth/refresh", "", nil, withCSRF()), http.StatusUnauthorized, "invalid_session")
}

func TestLogout(t *testing.T) {
	e := newEnv(t)
	u := e.login("ana@example.com")
	rec := e.call("POST", "/v1/auth/logout", "", nil, withCookie(u.refresh), withCSRF())
	expect(t, rec, http.StatusNoContent)
	if c := cookieFrom(rec, "st_refresh"); c == nil || c.MaxAge >= 0 {
		t.Fatal("logout debe borrar la cookie")
	}
	if _, code := refresh(e, u.refresh); code != http.StatusUnauthorized {
		t.Fatal("la sesión debe quedar revocada")
	}
	expect(t, e.call("GET", "/v1/me", u.token, nil), http.StatusUnauthorized)
	expect(t, e.call("POST", "/v1/auth/logout", "", nil, withCSRF()), http.StatusNoContent)
}

func TestAccessTokenValidation(t *testing.T) {
	e := newEnv(t)
	u := e.login("ana@example.com")
	expectProblem(t, e.call("GET", "/v1/me", "", nil), http.StatusUnauthorized, "unauthorized")
	expect(t, e.call("GET", "/v1/me", u.token+"x", nil), http.StatusUnauthorized)
	e.clock.Advance(16 * time.Minute)
	expect(t, e.call("GET", "/v1/me", u.token, nil), http.StatusUnauthorized)
}

func TestDevLoginDisabled(t *testing.T) {
	e := newEnv(t, func(c *controller.Config) { c.DevLoginEnabled = false })
	expect(t, e.call("POST", "/v1/auth/dev-login", "", map[string]string{"email": "a@example.com", "name": "A"}), http.StatusNotFound)
}
