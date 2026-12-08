package auth

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// URLs de Google por defecto (configurables en GoogleClient para pruebas).
const (
	GoogleAuthURL  = "https://accounts.google.com/o/oauth2/v2/auth"
	GoogleTokenURL = "https://oauth2.googleapis.com/token"
	GoogleJWKSURL  = "https://www.googleapis.com/oauth2/v3/certs"
)

// Errores del intercambio con Google.
var (
	ErrExchange = errors.New("intercambio de código fallido")
	ErrIDToken  = errors.New("id_token inválido")
)

// Identity es la identidad verificada de un id_token de Google.
type Identity struct {
	Subject string
	Email   string
	Name    string
	Picture string
}

// GoogleClient implementa el flujo Authorization Code + PKCE + verificación de id_token.
type GoogleClient struct {
	ClientID     string
	ClientSecret string
	RedirectURL  string
	AuthURL      string
	TokenURL     string
	HTTP         *http.Client
	Now          func() time.Time
	Keys         *JWKSCache
}

// NewGoogleClient crea el cliente con las URLs reales de Google y timeout de 10 s.
func NewGoogleClient(clientID, clientSecret, redirectURL string) *GoogleClient {
	hc := &http.Client{Timeout: 10 * time.Second}
	return &GoogleClient{
		ClientID: clientID, ClientSecret: clientSecret, RedirectURL: redirectURL,
		AuthURL: GoogleAuthURL, TokenURL: GoogleTokenURL, HTTP: hc, Now: time.Now,
		Keys: NewJWKSCache(GoogleJWKSURL, hc),
	}
}

// AuthCodeURL construye la URL de autorización.
func (g *GoogleClient) AuthCodeURL(state, nonce, codeChallenge string) string {
	q := url.Values{}
	q.Set("client_id", g.ClientID)
	q.Set("redirect_uri", g.RedirectURL)
	q.Set("response_type", "code")
	q.Set("scope", "openid email profile")
	q.Set("state", state)
	q.Set("nonce", nonce)
	q.Set("code_challenge", codeChallenge)
	q.Set("code_challenge_method", "S256")
	q.Set("prompt", "select_account")
	return g.AuthURL + "?" + q.Encode()
}

// Exchange canjea el código y verifica el id_token. Devuelve ErrExchange o ErrIDToken.
func (g *GoogleClient) Exchange(ctx context.Context, code, codeVerifier, nonce string) (Identity, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	form := url.Values{}
	form.Set("code", code)
	form.Set("client_id", g.ClientID)
	form.Set("client_secret", g.ClientSecret)
	form.Set("redirect_uri", g.RedirectURL)
	form.Set("grant_type", "authorization_code")
	form.Set("code_verifier", codeVerifier)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return Identity{}, ErrExchange
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := g.HTTP.Do(req)
	if err != nil {
		return Identity{}, ErrExchange
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil || resp.StatusCode != http.StatusOK {
		return Identity{}, ErrExchange
	}
	var tok struct {
		IDToken string `json:"id_token"`
	}
	if json.Unmarshal(body, &tok) != nil || tok.IDToken == "" {
		return Identity{}, ErrExchange
	}
	now := time.Now
	if g.Now != nil {
		now = g.Now
	}
	return VerifyIDToken(ctx, tok.IDToken, g.Keys, g.ClientID, nonce, now())
}

// ---- verificación del id_token ----

// KeySource devuelve la llave pública RSA para un kid.
type KeySource interface {
	Key(ctx context.Context, kid string) (*rsa.PublicKey, error)
}

// IDTokenSkew es la tolerancia de reloj del id_token.
const IDTokenSkew = 60 * time.Second

type audience []string

func (a *audience) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*a = audience{s}
		return nil
	}
	var list []string
	if err := json.Unmarshal(b, &list); err != nil {
		return err
	}
	*a = list
	return nil
}

type flexBool bool

func (f *flexBool) UnmarshalJSON(b []byte) error {
	switch string(b) {
	case "true", `"true"`:
		*f = true
	default:
		*f = false
	}
	return nil
}

// VerifyIDToken verifica un id_token RS256 de Google: firma con la JWKS, iss, aud, exp (60 s), nonce,
// email_verified y sub.
func VerifyIDToken(ctx context.Context, raw string, keys KeySource, clientID, nonce string, now time.Time) (Identity, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return Identity{}, ErrIDToken
	}
	hb, err1 := b64.DecodeString(parts[0])
	pb, err2 := b64.DecodeString(parts[1])
	sig, err3 := b64.DecodeString(parts[2])
	if err1 != nil || err2 != nil || err3 != nil {
		return Identity{}, ErrIDToken
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if json.Unmarshal(hb, &header) != nil || header.Alg != "RS256" || header.Kid == "" {
		return Identity{}, ErrIDToken
	}
	key, err := keys.Key(ctx, header.Kid)
	if err != nil || key == nil {
		return Identity{}, ErrIDToken
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], sig) != nil {
		return Identity{}, ErrIDToken
	}
	var c struct {
		Iss           string   `json:"iss"`
		Aud           audience `json:"aud"`
		Sub           string   `json:"sub"`
		Exp           int64    `json:"exp"`
		Iat           int64    `json:"iat"`
		Nonce         string   `json:"nonce"`
		Email         string   `json:"email"`
		EmailVerified flexBool `json:"email_verified"`
		Name          string   `json:"name"`
		Picture       string   `json:"picture"`
	}
	if json.Unmarshal(pb, &c) != nil {
		return Identity{}, ErrIDToken
	}
	if c.Iss != "accounts.google.com" && c.Iss != "https://accounts.google.com" {
		return Identity{}, ErrIDToken
	}
	audOK := false
	for _, a := range c.Aud {
		if a == clientID {
			audOK = true
		}
	}
	skew := int64(IDTokenSkew / time.Second)
	t := now.Unix()
	if !audOK || c.Exp == 0 || t > c.Exp+skew || (c.Iat != 0 && c.Iat > t+skew) {
		return Identity{}, ErrIDToken
	}
	if nonce == "" || !ConstantTimeEqual(c.Nonce, nonce) {
		return Identity{}, ErrIDToken
	}
	if !bool(c.EmailVerified) || c.Email == "" || c.Sub == "" {
		return Identity{}, ErrIDToken
	}
	return Identity{Subject: c.Sub, Email: c.Email, Name: c.Name, Picture: c.Picture}, nil
}

// ---- JWKS ----

// JWKSMinTTL es la vida mínima de la caché de llaves.
const JWKSMinTTL = 5 * time.Minute

// JWKSCache descarga y cachea una JWKS respetando Cache-Control: max-age (mínimo 5 min) y la recarga
// si llega un kid desconocido (como mucho una vez cada 10 s).
type JWKSCache struct {
	URL  string
	HTTP *http.Client
	Now  func() time.Time

	mu        sync.Mutex
	keys      map[string]*rsa.PublicKey
	expires   time.Time
	lastFetch time.Time
}

// NewJWKSCache crea la caché.
func NewJWKSCache(url string, hc *http.Client) *JWKSCache {
	return &JWKSCache{URL: url, HTTP: hc, Now: time.Now}
}

// Key implementa KeySource.
func (c *JWKSCache) Key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.Now()
	if c.keys != nil && now.Before(c.expires) {
		if k := c.keys[kid]; k != nil {
			return k, nil
		}
		if now.Sub(c.lastFetch) < 10*time.Second {
			return nil, ErrIDToken
		}
	}
	if err := c.fetchLocked(ctx, now); err != nil {
		return nil, err
	}
	if k := c.keys[kid]; k != nil {
		return k, nil
	}
	return nil, ErrIDToken
}

func (c *JWKSCache) fetchLocked(ctx context.Context, now time.Time) error {
	c.lastFetch = now
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL, nil)
	if err != nil {
		return ErrIDToken
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return ErrIDToken
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil || resp.StatusCode != http.StatusOK {
		return ErrIDToken
	}
	keys, err := ParseJWKS(body)
	if err != nil {
		return err
	}
	c.keys = keys
	c.expires = now.Add(cacheTTL(resp.Header.Get("Cache-Control")))
	return nil
}

func cacheTTL(cacheControl string) time.Duration {
	ttl := JWKSMinTTL
	for _, d := range strings.Split(cacheControl, ",") {
		d = strings.TrimSpace(strings.ToLower(d))
		if v, ok := strings.CutPrefix(d, "max-age="); ok {
			if n, err := strconv.Atoi(v); err == nil && time.Duration(n)*time.Second > ttl {
				ttl = time.Duration(n) * time.Second
			}
		}
	}
	return ttl
}

// JWK es una llave pública RSA en formato JWK.
type JWK struct {
	Kid string `json:"kid"`
	Kty string `json:"kty"`
	Alg string `json:"alg,omitempty"`
	Use string `json:"use,omitempty"`
	N   string `json:"n"`
	E   string `json:"e"`
}

// PublicJWK convierte una llave pública en JWK (útil en pruebas).
func PublicJWK(kid string, pub *rsa.PublicKey) JWK {
	return JWK{Kid: kid, Kty: "RSA", Alg: "RS256", Use: "sig",
		N: b64.EncodeToString(pub.N.Bytes()), E: b64.EncodeToString(big.NewInt(int64(pub.E)).Bytes())}
}

// ParseJWKS lee una JWKS y devuelve las llaves RSA por kid (ignora llaves de otros tipos).
func ParseJWKS(data []byte) (map[string]*rsa.PublicKey, error) {
	var set struct {
		Keys []JWK `json:"keys"`
	}
	if json.Unmarshal(data, &set) != nil {
		return nil, ErrIDToken
	}
	out := make(map[string]*rsa.PublicKey, len(set.Keys))
	for _, k := range set.Keys {
		if k.Kty != "RSA" || k.Kid == "" || (k.Use != "" && k.Use != "sig") {
			continue
		}
		n, err1 := b64.DecodeString(k.N)
		e, err2 := b64.DecodeString(k.E)
		if err1 != nil || err2 != nil || len(e) == 0 || len(e) > 4 || len(n) < 256 {
			continue
		}
		out[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	}
	if len(out) == 0 {
		return nil, ErrIDToken
	}
	return out, nil
}
