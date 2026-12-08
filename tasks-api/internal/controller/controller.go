// Package controller contiene los casos de uso de SpeedyTasks y la autorización.
//
// Regla de oro: todo recurso se resuelve hasta su workspace y se comprueba la membresía del usuario;
// sin membresía la respuesta es ErrNotFound (no se revela la existencia), con rol insuficiente ErrForbidden.
package controller

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/speedygo-app2/tasks-api/internal/auth"
	"github.com/speedygo-app2/tasks-api/internal/model"
	"github.com/speedygo-app2/tasks-api/internal/repository"
)

// Google es el proveedor OIDC (implementado por auth.GoogleClient).
type Google interface {
	AuthCodeURL(state, nonce, codeChallenge string) string
	Exchange(ctx context.Context, code, codeVerifier, nonce string) (auth.Identity, error)
}

// Config son los parámetros del controller.
type Config struct {
	AccessSecret    []byte
	AccessTTL       time.Duration
	RefreshTTL      time.Duration
	SessionMaxAge   time.Duration
	AllowedDomains  []string
	PublicWebURL    string
	DevLoginEnabled bool
}

// Límites de negocio.
const (
	MaxColumns       = 20
	MaxLabels        = 100
	MaxTasksList     = 2000
	MaxMyTasks       = 2000
	InvitationTTL    = 7 * 24 * time.Hour
	OAuthStateTTL    = 10 * time.Minute
	sessionCacheTTL  = 30 * time.Second
	sessionCacheSize = 10000
)

// Service implementa los casos de uso.
type Service struct {
	repo   repository.Repository
	google Google
	cfg    Config
	log    *slog.Logger
	oauth  *auth.Signer

	// Now es el reloj (reemplazable en pruebas).
	Now func() time.Time

	cacheMu sync.Mutex
	cache   map[string]sessionCacheEntry
}

type sessionCacheEntry struct {
	userID  string
	active  bool
	checked time.Time
}

// New crea el servicio. google puede ser nil si solo hay dev-login.
func New(repo repository.Repository, google Google, cfg Config, log *slog.Logger) *Service {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Service{
		repo:   repo,
		google: google,
		cfg:    cfg,
		log:    log,
		oauth:  auth.NewSigner(auth.DeriveKey(cfg.AccessSecret, "speedytasks/oauth-state-cookie/v1")),
		Now:    time.Now,
		cache:  map[string]sessionCacheEntry{},
	}
}

// GoogleEnabled indica si el login con Google está configurado.
func (s *Service) GoogleEnabled() bool { return s.google != nil }

// DevLoginEnabled indica si dev-login está habilitado.
func (s *Service) DevLoginEnabled() bool { return s.cfg.DevLoginEnabled }

// Ping comprueba la base de datos.
func (s *Service) Ping(ctx context.Context) error { return s.repo.Ping(ctx) }

func (s *Service) now() time.Time { return s.Now().UTC().Truncate(time.Microsecond) }

// internal registra el error interno (sin datos sensibles) y devuelve ErrInternal.
func (s *Service) internal(ctx context.Context, op string, err error) error {
	var me *model.Error
	if errors.As(err, &me) {
		return err
	}
	if errors.Is(err, context.Canceled) {
		return model.ErrUnavailable
	}
	s.log.ErrorContext(ctx, "error interno", "op", op, "error", err.Error())
	return model.ErrInternal
}

// ---- autorización ----

// membership devuelve el rol del usuario en el workspace o ErrNotFound si no es miembro.
func (s *Service) membership(ctx context.Context, workspaceID, userID string) (model.Role, error) {
	m, err := s.repo.GetMember(ctx, workspaceID, userID)
	if errors.Is(err, model.ErrNotFound) {
		return "", model.ErrNotFound
	}
	if err != nil {
		return "", s.internal(ctx, "membership", err)
	}
	return m.Role, nil
}

func require(role, min model.Role) error {
	if !role.AtLeast(min) {
		return model.ErrForbidden
	}
	return nil
}

// projectAccess carga el proyecto y comprueba membresía (y rol mínimo si min != "").
func (s *Service) projectAccess(ctx context.Context, userID, projectID string, min model.Role) (model.Project, model.Role, error) {
	if !model.ValidUUID(projectID) {
		return model.Project{}, "", model.ErrNotFound
	}
	p, err := s.repo.GetProject(ctx, projectID)
	if err != nil {
		return p, "", s.notFoundOrInternal(ctx, "get project", err)
	}
	role, err := s.membership(ctx, p.WorkspaceID, userID)
	if err != nil {
		return p, "", err
	}
	if min != "" {
		if err := require(role, min); err != nil {
			return p, role, err
		}
	}
	return p, role, nil
}

func (s *Service) workspaceAccess(ctx context.Context, userID, workspaceID string, min model.Role) (model.Role, error) {
	if !model.ValidUUID(workspaceID) {
		return "", model.ErrNotFound
	}
	role, err := s.membership(ctx, workspaceID, userID)
	if err != nil {
		return "", err
	}
	if min != "" {
		if err := require(role, min); err != nil {
			return role, err
		}
	}
	return role, nil
}

func (s *Service) notFoundOrInternal(ctx context.Context, op string, err error) error {
	if errors.Is(err, model.ErrNotFound) {
		return model.ErrNotFound
	}
	return s.internal(ctx, op, err)
}

// ---- validación ----

var (
	colorRe = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)
	keyRe   = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,5}$`)
)

func invalid(detail string) error { return model.ErrInvalidInput.WithDetail(detail) }

// text normaliza (trim) y valida la longitud en caracteres.
func text(field, v string, min, max int) (string, error) {
	v = strings.TrimSpace(v)
	n := utf8.RuneCountInString(v)
	// PostgreSQL no admite el carácter NUL en columnas text: se rechaza aquí (400) en vez de fallar con 500.
	if strings.ContainsRune(v, 0) {
		return "", invalid(field + ": contiene caracteres no permitidos")
	}
	if !utf8.ValidString(v) || n < min || n > max {
		if min > 0 {
			return "", invalid(field + ": debe tener entre " + itoa(min) + " y " + itoa(max) + " caracteres")
		}
		return "", invalid(field + ": máximo " + itoa(max) + " caracteres")
	}
	return v, nil
}

func validColor(field, v string) (string, error) {
	if !colorRe.MatchString(v) {
		return "", invalid(field + ": debe tener el formato #RRGGBB")
	}
	return strings.ToUpper(v), nil
}

func normalizeEmail(v string) (string, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	for _, r := range v {
		if r < 0x20 || r == 0x7f { // incluye NUL, que PostgreSQL no admite
			return "", invalid("email: correo no válido")
		}
	}
	local, domain, ok := strings.Cut(v, "@")
	if !ok || local == "" || domain == "" || len(v) > 254 || strings.ContainsAny(v, " \t\r\n<>,;\"") ||
		strings.Contains(domain, "@") || !strings.Contains(domain, ".") {
		return "", invalid("email: correo no válido")
	}
	return v, nil
}

func emailDomain(email string) string {
	i := strings.LastIndexByte(email, '@')
	if i < 0 {
		return ""
	}
	return strings.ToLower(email[i+1:])
}

func (s *Service) domainAllowed(email string) bool {
	if len(s.cfg.AllowedDomains) == 0 {
		return true
	}
	d := emailDomain(email)
	for _, a := range s.cfg.AllowedDomains {
		if strings.EqualFold(a, d) {
			return true
		}
	}
	return false
}

// uniqueIDs valida formato UUID, elimina duplicados y limita la cantidad.
func uniqueIDs(field string, ids []string, max int) ([]string, error) {
	seen := map[string]bool{}
	out := []string{}
	for _, id := range ids {
		id = strings.ToLower(id)
		if !model.ValidUUID(id) {
			return nil, invalid(field + ": identificador no válido")
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	if len(out) > max {
		return nil, invalid(field + ": máximo " + itoa(max) + " elementos")
	}
	return out, nil
}

func itoa(n int) string { return strconv.Itoa(n) }

func strPtr(s string) *string { return &s }

func normalizeLower(v string) string { return strings.ToLower(strings.TrimSpace(v)) }
