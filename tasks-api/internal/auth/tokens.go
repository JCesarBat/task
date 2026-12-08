// Package auth contiene las primitivas de autenticación de SpeedyTasks, solo con la biblioteca estándar:
// access tokens JWT HS256, refresh tokens opacos, cookies firmadas, PKCE y el cliente de Google (OIDC).
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

var b64 = base64.RawURLEncoding

// ErrInvalidToken es el error genérico de cualquier token o valor firmado inválido.
var ErrInvalidToken = errors.New("token inválido")

// RandomToken devuelve n bytes aleatorios en base64url sin relleno.
func RandomToken(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		panic(err)
	}
	return b64.EncodeToString(buf)
}

// ConstantTimeEqual compara dos cadenas en tiempo constante.
func ConstantTimeEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// DeriveKey deriva una sub-llave HMAC-SHA256(secret, label).
func DeriveKey(secret []byte, label string) []byte {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(label))
	return m.Sum(nil)
}

// SHA256 devuelve el hash SHA-256 de s.
func SHA256(s string) []byte {
	sum := sha256.Sum256([]byte(s))
	return sum[:]
}

// ---- PKCE ----

// PKCEChallengeS256 calcula code_challenge = BASE64URL(SHA256(verifier)).
func PKCEChallengeS256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return b64.EncodeToString(sum[:])
}

// ---- access token (JWT HS256) ----

// AccessIssuer es el emisor de los access tokens.
const AccessIssuer = "speedytasks"

// AccessClaims son los claims del access token.
type AccessClaims struct {
	Issuer    string `json:"iss"`
	Subject   string `json:"sub"`
	SessionID string `json:"sid"`
	IssuedAt  int64  `json:"iat"`
	ExpiresAt int64  `json:"exp"`
}

var hs256Header = b64.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))

// SignAccess firma un access token HS256.
func SignAccess(secret []byte, c AccessClaims) (string, error) {
	payload, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	input := hs256Header + "." + b64.EncodeToString(payload)
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(input))
	return input + "." + b64.EncodeToString(m.Sum(nil)), nil
}

// AccessSkew es la tolerancia de reloj del access token.
const AccessSkew = 30 * time.Second

// VerifyAccess comprueba alg=HS256 exacto, firma, iss y exp (con 30 s de tolerancia).
func VerifyAccess(secret []byte, raw string, now time.Time) (AccessClaims, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return AccessClaims{}, ErrInvalidToken
	}
	hb, err1 := b64.DecodeString(parts[0])
	pb, err2 := b64.DecodeString(parts[1])
	sig, err3 := b64.DecodeString(parts[2])
	if err1 != nil || err2 != nil || err3 != nil {
		return AccessClaims{}, ErrInvalidToken
	}
	var header struct {
		Alg string `json:"alg"`
	}
	if json.Unmarshal(hb, &header) != nil || header.Alg != "HS256" {
		return AccessClaims{}, ErrInvalidToken
	}
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(parts[0] + "." + parts[1]))
	if !hmac.Equal(sig, m.Sum(nil)) {
		return AccessClaims{}, ErrInvalidToken
	}
	var c AccessClaims
	if json.Unmarshal(pb, &c) != nil {
		return AccessClaims{}, ErrInvalidToken
	}
	if c.Issuer != AccessIssuer || c.Subject == "" || c.SessionID == "" || c.ExpiresAt == 0 ||
		now.Unix() > c.ExpiresAt+int64(AccessSkew/time.Second) {
		return AccessClaims{}, ErrInvalidToken
	}
	return c, nil
}

// ---- refresh token ----

const refreshPrefix = "str_"

// NewRefreshToken crea str_<32hex id de sesión>.<43 base64url secreto> y su SHA-256.
func NewRefreshToken(sessionID string) (token string, hash []byte) {
	token = refreshPrefix + strings.ReplaceAll(sessionID, "-", "") + "." + RandomToken(32)
	return token, SHA256(token)
}

// ParseRefreshToken extrae el id de sesión (UUID canónico) de un refresh token bien formado.
func ParseRefreshToken(token string) (sessionID string, ok bool) {
	if len(token) != len(refreshPrefix)+32+1+43 || !strings.HasPrefix(token, refreshPrefix) {
		return "", false
	}
	rest := token[len(refreshPrefix):]
	idHex, secret := rest[:32], rest[33:]
	if rest[32] != '.' {
		return "", false
	}
	if _, err := hex.DecodeString(idHex); err != nil || strings.ToLower(idHex) != idHex {
		return "", false
	}
	if _, err := b64.DecodeString(secret); err != nil {
		return "", false
	}
	return idHex[0:8] + "-" + idHex[8:12] + "-" + idHex[12:16] + "-" + idHex[16:20] + "-" + idHex[20:32], true
}

// ---- valores firmados (cookies) ----

// Signer firma valores JSON con HMAC-SHA256: base64url(json) "." base64url(mac).
type Signer struct{ key []byte }

// NewSigner crea un firmador con la llave dada (usar una sub-llave derivada).
func NewSigner(key []byte) *Signer { return &Signer{key: append([]byte(nil), key...)} }

func (s *Signer) mac(data string) []byte {
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

// Encode serializa y firma v.
func (s *Signer) Encode(v any) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	data := b64.EncodeToString(raw)
	return data + "." + b64.EncodeToString(s.mac(data)), nil
}

// Decode verifica la firma (tiempo constante) y deserializa en v.
func (s *Signer) Decode(value string, v any) error {
	data, sigB64, ok := strings.Cut(value, ".")
	if !ok || len(value) > 8192 {
		return ErrInvalidToken
	}
	sig, err := b64.DecodeString(sigB64)
	if err != nil || !hmac.Equal(sig, s.mac(data)) {
		return ErrInvalidToken
	}
	raw, err := b64.DecodeString(data)
	if err != nil || json.Unmarshal(raw, v) != nil {
		return ErrInvalidToken
	}
	return nil
}
