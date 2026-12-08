package httphandler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/speedygo-app2/tasks-api/internal/controller"
	"github.com/speedygo-app2/tasks-api/internal/model"
)

type ctxKey int

const correlationKey ctxKey = 1

func validCorrelationID(v string) bool {
	if v == "" || len(v) > 64 {
		return false
	}
	for _, c := range v {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

// correlation reutiliza X-Correlation-ID si es válido o genera uno, y lo devuelve en la respuesta.
func (h *Handler) correlation(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(CorrelationHdr)
		if !validCorrelationID(id) {
			var b [16]byte
			_, _ = rand.Read(b[:])
			id = hex.EncodeToString(b[:])
		}
		w.Header().Set(CorrelationHdr, id)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), correlationKey, id)))
	})
}

func (h *Handler) logger(ctx context.Context) *slog.Logger {
	if id, ok := ctx.Value(correlationKey).(string); ok {
		return h.log.With("correlation_id", id)
	}
	return h.log
}

type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (s *statusWriter) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	n, err := s.ResponseWriter.Write(b)
	s.bytes += n
	return n, err
}

func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// logRequests registra método, patrón de ruta, estado y duración. Nunca query, cabeceras ni cuerpos.
func (h *Handler) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		if strings.HasPrefix(r.URL.Path, "/health/") {
			return
		}
		route := r.Pattern
		if route == "" || route == "/" {
			route = "unmatched"
		}
		status := sw.status
		if status == 0 {
			status = http.StatusOK
		}
		h.logger(r.Context()).LogAttrs(r.Context(), slog.LevelInfo, "http_request",
			slog.String("method", r.Method), slog.String("route", route), slog.Int("status", status),
			slog.Int("bytes", sw.bytes), slog.Int64("duration_ms", time.Since(start).Milliseconds()))
	})
}

// recoverer convierte un panic en 500 problem+json.
func (h *Handler) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				h.logger(r.Context()).ErrorContext(r.Context(), "panic recuperado", "route", r.Pattern)
				h.problem(w, r, model.ErrInternal)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// limitBody limita todos los cuerpos a 1 MiB.
func (h *Handler) limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, MaxBodyBytes)
		}
		next.ServeHTTP(w, r)
	})
}

// secureHeaders añade cabeceras defensivas; las respuestas de la API no se cachean.
func (h *Handler) secureHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("Cache-Control", "no-store")
		hd.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// authed exige Authorization: Bearer <access token> válido.
func (h *Handler) authed(fn func(http.ResponseWriter, *http.Request, controller.Principal)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scheme, tok, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(tok) == "" {
			h.problem(w, r, model.ErrUnauthorized)
			return
		}
		p, err := h.svc.Authenticate(r.Context(), strings.TrimSpace(tok))
		if err != nil {
			h.problem(w, r, err)
			return
		}
		fn(w, r, p)
	}
}
