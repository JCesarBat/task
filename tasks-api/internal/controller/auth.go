package controller

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/speedygo-app2/tasks-api/internal/auth"
	"github.com/speedygo-app2/tasks-api/internal/model"
)

// Códigos de error del login que se envían a la SPA en ?error=.
const (
	LoginErrState      = "oauth_state"
	LoginErrExchange   = "oauth_exchange"
	LoginErrToken      = "oauth_token"
	LoginErrDomain     = "domain_not_allowed"
	LoginErrInternal   = "internal"
	devGoogleSubPrefix = "dev:"
)

// Principal es el usuario autenticado de una petición.
type Principal struct {
	UserID    string
	SessionID string
}

// TokenResponse es la respuesta de /auth/refresh y /auth/dev-login.
type TokenResponse struct {
	AccessToken string     `json:"access_token"`
	TokenType   string     `json:"token_type"`
	ExpiresIn   int        `json:"expires_in"`
	User        model.User `json:"user"`
}

type oauthState struct {
	State    string `json:"state"`
	Nonce    string `json:"nonce"`
	Verifier string `json:"verifier"`
	ReturnTo string `json:"return_to"`
	Exp      int64  `json:"exp"`
}

// SafeReturnTo acepta solo rutas relativas que empiezan por "/" (no "//", sin "\" ni caracteres de control).
func SafeReturnTo(v string) string {
	if v == "" || len(v) > 2048 || !strings.HasPrefix(v, "/") || strings.HasPrefix(v, "//") || strings.Contains(v, `\`) {
		return "/"
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return "/"
		}
	}
	return v
}

// BeginGoogleLogin genera state, nonce y code_verifier; devuelve la URL de Google y el valor firmado
// de la cookie st_oauth.
func (s *Service) BeginGoogleLogin(returnTo string) (authURL, stateCookie string, err error) {
	if s.google == nil {
		return "", "", model.ErrNotFound
	}
	st := oauthState{
		State:    auth.RandomToken(32),
		Nonce:    auth.RandomToken(32),
		Verifier: auth.RandomToken(32),
		ReturnTo: SafeReturnTo(returnTo),
		Exp:      s.now().Add(OAuthStateTTL).Unix(),
	}
	cookie, err := s.oauth.Encode(st)
	if err != nil {
		return "", "", err
	}
	return s.google.AuthCodeURL(st.State, st.Nonce, auth.PKCEChallengeS256(st.Verifier)), cookie, nil
}

// LoginResult es el resultado del callback: siempre una redirección; RefreshToken solo si hubo éxito.
type LoginResult struct {
	RedirectURL  string
	RefreshToken string
}

func (s *Service) loginError(code string) LoginResult {
	return LoginResult{RedirectURL: s.cfg.PublicWebURL + "/login?error=" + code}
}

// FinishGoogleLogin valida state (cookie firmada, tiempo constante), canjea el código, verifica el
// id_token, aplica la lista de dominios, hace upsert del usuario y crea la sesión.
func (s *Service) FinishGoogleLogin(ctx context.Context, stateCookie, state, code string) LoginResult {
	if s.google == nil {
		return s.loginError(LoginErrInternal)
	}
	var st oauthState
	if stateCookie == "" || state == "" || s.oauth.Decode(stateCookie, &st) != nil ||
		st.State == "" || s.now().Unix() > st.Exp || !auth.ConstantTimeEqual(st.State, state) {
		return s.loginError(LoginErrState)
	}
	if code == "" {
		return s.loginError(LoginErrExchange)
	}
	id, err := s.google.Exchange(ctx, code, st.Verifier, st.Nonce)
	if err != nil {
		if errors.Is(err, auth.ErrIDToken) {
			s.log.WarnContext(ctx, "id_token rechazado")
			return s.loginError(LoginErrToken)
		}
		s.log.WarnContext(ctx, "intercambio con Google fallido")
		return s.loginError(LoginErrExchange)
	}
	if !s.domainAllowed(id.Email) {
		return s.loginError(LoginErrDomain)
	}
	name := strings.TrimSpace(id.Name)
	if name == "" {
		name, _, _ = strings.Cut(id.Email, "@")
	}
	now := s.now()
	user, err := s.repo.UpsertGoogleUser(ctx, model.User{
		ID: model.NewID(), GoogleSub: id.Subject, Email: strings.ToLower(id.Email), Name: truncate(name, 120),
		AvatarURL: safeAvatar(id.Picture), CreatedAt: now, LastLoginAt: now,
	})
	if err != nil {
		_ = s.internal(ctx, "upsert user", err)
		return s.loginError(LoginErrInternal)
	}
	token, err := s.createSession(ctx, user.ID)
	if err != nil {
		_ = s.internal(ctx, "create session", err)
		return s.loginError(LoginErrInternal)
	}
	return LoginResult{
		RedirectURL:  s.cfg.PublicWebURL + "/auth/callback?return_to=" + url.QueryEscape(SafeReturnTo(st.ReturnTo)),
		RefreshToken: token,
	}
}

func safeAvatar(v string) string {
	if len(v) > 2048 || !strings.HasPrefix(v, "https://") {
		return ""
	}
	return v
}

func truncate(v string, max int) string {
	r := []rune(v)
	if len(r) > max {
		return string(r[:max])
	}
	return v
}

// DevLoginInput es el cuerpo de /auth/dev-login.
type DevLoginInput struct {
	Email string `json:"email"`
	Name  string `json:"name"`
}

// DevLogin crea/usa el usuario "dev:"+email y abre una sesión (solo si está habilitado).
func (s *Service) DevLogin(ctx context.Context, in DevLoginInput) (TokenResponse, string, error) {
	if !s.cfg.DevLoginEnabled {
		return TokenResponse{}, "", model.ErrNotFound
	}
	email, err := normalizeEmail(in.Email)
	if err != nil {
		return TokenResponse{}, "", err
	}
	if !s.domainAllowed(email) {
		return TokenResponse{}, "", model.ErrDomainNotAllowed
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name, _, _ = strings.Cut(email, "@")
	}
	if name, err = text("name", name, 1, 80); err != nil {
		return TokenResponse{}, "", err
	}
	now := s.now()
	user, err := s.repo.UpsertGoogleUser(ctx, model.User{
		ID: model.NewID(), GoogleSub: devGoogleSubPrefix + email, Email: email, Name: name, CreatedAt: now, LastLoginAt: now,
	})
	if err != nil {
		return TokenResponse{}, "", s.internal(ctx, "dev upsert user", err)
	}
	token, err := s.createSession(ctx, user.ID)
	if err != nil {
		return TokenResponse{}, "", s.internal(ctx, "dev create session", err)
	}
	sid, _ := auth.ParseRefreshToken(token)
	resp, err := s.tokenResponse(user, sid)
	return resp, token, err
}

func (s *Service) createSession(ctx context.Context, userID string) (string, error) {
	now := s.now()
	sid := model.NewID()
	token, hash := auth.NewRefreshToken(sid)
	maxExp := now.Add(s.cfg.SessionMaxAge)
	exp := now.Add(s.cfg.RefreshTTL)
	if exp.After(maxExp) {
		exp = maxExp
	}
	err := s.repo.CreateSession(ctx, model.Session{
		ID: sid, UserID: userID, RefreshHash: hash, CreatedAt: now, RefreshedAt: now, ExpiresAt: exp, MaxExpiresAt: maxExp,
	})
	return token, err
}

func (s *Service) tokenResponse(user model.User, sessionID string) (TokenResponse, error) {
	now := s.now()
	tok, err := auth.SignAccess(s.cfg.AccessSecret, auth.AccessClaims{
		Issuer: auth.AccessIssuer, Subject: user.ID, SessionID: sessionID,
		IssuedAt: now.Unix(), ExpiresAt: now.Add(s.cfg.AccessTTL).Unix(),
	})
	if err != nil {
		return TokenResponse{}, err
	}
	return TokenResponse{AccessToken: tok, TokenType: "Bearer", ExpiresIn: int(s.cfg.AccessTTL / time.Second), User: user}, nil
}

// Refresh rota el refresh token. Presentar el token anterior revoca la sesión (robo).
// Devuelve ErrInvalidSession ante cualquier problema (sin revelar el motivo).
func (s *Service) Refresh(ctx context.Context, token string) (TokenResponse, string, error) {
	sid, ok := auth.ParseRefreshToken(token)
	if !ok {
		return TokenResponse{}, "", model.ErrInvalidSession
	}
	sess, err := s.repo.GetSession(ctx, sid)
	if errors.Is(err, model.ErrNotFound) {
		return TokenResponse{}, "", model.ErrInvalidSession
	}
	if err != nil {
		return TokenResponse{}, "", s.internal(ctx, "get session", err)
	}
	now := s.now()
	hash := auth.SHA256(token)
	if subtle.ConstantTimeCompare(hash, sess.RefreshHash) != 1 {
		if len(sess.PreviousRefreshHash) > 0 && subtle.ConstantTimeCompare(hash, sess.PreviousRefreshHash) == 1 && sess.RevokedAt == nil {
			if err := s.repo.RevokeSession(ctx, sid, now); err != nil {
				return TokenResponse{}, "", s.internal(ctx, "revoke session", err)
			}
			s.forgetSession(sid)
			s.log.WarnContext(ctx, "reutilización de refresh token: sesión revocada", "session_id", sid)
		}
		return TokenResponse{}, "", model.ErrInvalidSession
	}
	if sess.RevokedAt != nil || !now.Before(sess.ExpiresAt) || !now.Before(sess.MaxExpiresAt) {
		return TokenResponse{}, "", model.ErrInvalidSession
	}
	newToken, newHash := auth.NewRefreshToken(sid)
	exp := now.Add(s.cfg.RefreshTTL)
	if exp.After(sess.MaxExpiresAt) {
		exp = sess.MaxExpiresAt
	}
	if err := s.repo.RotateSession(ctx, sid, sess.RefreshHash, newHash, now, exp); err != nil {
		if errors.Is(err, model.ErrNotFound) {
			return TokenResponse{}, "", model.ErrInvalidSession
		}
		return TokenResponse{}, "", s.internal(ctx, "rotate session", err)
	}
	user, err := s.repo.GetUser(ctx, sess.UserID)
	if err != nil {
		return TokenResponse{}, "", s.internal(ctx, "get user", err)
	}
	resp, err := s.tokenResponse(user, sid)
	if err != nil {
		return TokenResponse{}, "", s.internal(ctx, "sign access", err)
	}
	return resp, newToken, nil
}

// Logout revoca la sesión del refresh token si es válido (actual o anterior). Nunca falla hacia fuera.
func (s *Service) Logout(ctx context.Context, token string) error {
	sid, ok := auth.ParseRefreshToken(token)
	if !ok {
		return nil
	}
	sess, err := s.repo.GetSession(ctx, sid)
	if err != nil {
		return nil
	}
	hash := auth.SHA256(token)
	cur := subtle.ConstantTimeCompare(hash, sess.RefreshHash) == 1
	prev := len(sess.PreviousRefreshHash) > 0 && subtle.ConstantTimeCompare(hash, sess.PreviousRefreshHash) == 1
	if cur || prev {
		if err := s.repo.RevokeSession(ctx, sid, s.now()); err != nil {
			return s.internal(ctx, "logout", err)
		}
		s.forgetSession(sid)
	}
	return nil
}

// Authenticate verifica el access token y que la sesión no esté revocada (caché de 30 s).
func (s *Service) Authenticate(ctx context.Context, accessToken string) (Principal, error) {
	c, err := auth.VerifyAccess(s.cfg.AccessSecret, accessToken, s.Now())
	if err != nil || !model.ValidUUID(c.Subject) || !model.ValidUUID(c.SessionID) {
		return Principal{}, model.ErrUnauthorized
	}
	now := s.Now()
	s.cacheMu.Lock()
	e, ok := s.cache[c.SessionID]
	s.cacheMu.Unlock()
	if !ok || now.Sub(e.checked) > sessionCacheTTL || now.Before(e.checked) {
		sess, err := s.repo.GetSession(ctx, c.SessionID)
		switch {
		case errors.Is(err, model.ErrNotFound):
			e = sessionCacheEntry{active: false, checked: now}
		case err != nil:
			return Principal{}, s.internal(ctx, "auth session", err)
		default:
			e = sessionCacheEntry{userID: sess.UserID, active: sess.RevokedAt == nil, checked: now}
		}
		s.cacheMu.Lock()
		if len(s.cache) >= sessionCacheSize {
			for k, v := range s.cache {
				if now.Sub(v.checked) > sessionCacheTTL {
					delete(s.cache, k)
				}
			}
			if len(s.cache) >= sessionCacheSize {
				s.cache = map[string]sessionCacheEntry{}
			}
		}
		s.cache[c.SessionID] = e
		s.cacheMu.Unlock()
	}
	if !e.active || e.userID != c.Subject {
		return Principal{}, model.ErrUnauthorized
	}
	return Principal{UserID: c.Subject, SessionID: c.SessionID}, nil
}

func (s *Service) forgetSession(sid string) {
	s.cacheMu.Lock()
	delete(s.cache, sid)
	s.cacheMu.Unlock()
}

// Me devuelve el usuario actual.
func (s *Service) Me(ctx context.Context, p Principal) (model.User, error) {
	u, err := s.repo.GetUser(ctx, p.UserID)
	if err != nil {
		if errors.Is(err, model.ErrNotFound) {
			return u, model.ErrUnauthorized
		}
		return u, s.internal(ctx, "me", err)
	}
	return u, nil
}
