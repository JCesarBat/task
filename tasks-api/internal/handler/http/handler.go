// Package httphandler expone la API HTTP de tasks-api con net/http (patrones de Go 1.22).
package httphandler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/speedygo-app2/tasks-api/internal/controller"
	"github.com/speedygo-app2/tasks-api/internal/model"
)

// Nombres de cookies y cabeceras.
const (
	CookieOAuth     = "st_oauth"
	CookieRefresh   = "st_refresh"
	CSRFHeader      = "X-Requested-With"
	CSRFValue       = "speedytasks"
	CorrelationHdr  = "X-Correlation-ID"
	MaxBodyBytes    = 1 << 20
	oauthCookieLife = 600
)

// Options configura el handler.
type Options struct {
	CookiePath   string
	CookieSecure bool
	RefreshTTL   time.Duration
	Swagger      bool
	Version      string
}

// Handler agrupa dependencias de los endpoints.
type Handler struct {
	svc    *controller.Service
	log    *slog.Logger
	opt    Options
	routes []routeInfo
}

type routeInfo struct {
	method, path, summary string
	auth                  bool
}

// New construye el http.Handler completo con middlewares.
func New(svc *controller.Service, log *slog.Logger, opt Options) http.Handler {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if opt.CookiePath == "" {
		opt.CookiePath = "/api/v1/auth"
	}
	h := &Handler{svc: svc, log: log, opt: opt}
	mux := http.NewServeMux()
	h.register(mux)
	var root http.Handler = mux
	root = h.secureHeaders(root)
	root = h.limitBody(root)
	root = h.recoverer(root)
	root = h.logRequests(root)
	root = h.correlation(root)
	return root
}

func (h *Handler) handle(mux *http.ServeMux, method, path, summary string, fn http.HandlerFunc) {
	h.routes = append(h.routes, routeInfo{method: method, path: path, summary: summary})
	mux.HandleFunc(method+" "+path, fn)
}

func (h *Handler) handleAuth(mux *http.ServeMux, method, path, summary string, fn func(http.ResponseWriter, *http.Request, controller.Principal)) {
	h.routes = append(h.routes, routeInfo{method: method, path: path, summary: summary, auth: true})
	mux.HandleFunc(method+" "+path, h.authed(fn))
}

func (h *Handler) register(mux *http.ServeMux) {
	mux.HandleFunc("GET /health/live", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("GET /health/ready", h.ready)

	if h.svc.GoogleEnabled() {
		h.handle(mux, "GET", "/v1/auth/google/start", "Inicia el login con Google", h.googleStart)
		h.handle(mux, "GET", "/v1/auth/google/callback", "Callback OAuth de Google", h.googleCallback)
	}
	h.handle(mux, "POST", "/v1/auth/refresh", "Rota el refresh token y emite access token", h.refresh)
	h.handle(mux, "POST", "/v1/auth/logout", "Cierra la sesión", h.logout)
	if h.svc.DevLoginEnabled() {
		h.handle(mux, "POST", "/v1/auth/dev-login", "Login de desarrollo", h.devLogin)
	}
	h.handleAuth(mux, "GET", "/v1/me", "Usuario actual", h.me)

	h.handleAuth(mux, "GET", "/v1/workspaces", "Mis espacios de trabajo", h.listWorkspaces)
	h.handleAuth(mux, "POST", "/v1/workspaces", "Crear espacio de trabajo", h.createWorkspace)
	h.handleAuth(mux, "GET", "/v1/workspaces/{wid}", "Ver espacio de trabajo", h.getWorkspace)
	h.handleAuth(mux, "PATCH", "/v1/workspaces/{wid}", "Renombrar espacio de trabajo", h.renameWorkspace)
	h.handleAuth(mux, "DELETE", "/v1/workspaces/{wid}", "Borrar espacio de trabajo", h.deleteWorkspace)
	h.handleAuth(mux, "GET", "/v1/workspaces/{wid}/members", "Miembros", h.listMembers)
	h.handleAuth(mux, "PATCH", "/v1/workspaces/{wid}/members/{uid}", "Cambiar rol", h.changeRole)
	h.handleAuth(mux, "DELETE", "/v1/workspaces/{wid}/members/{uid}", "Quitar miembro o salir", h.removeMember)
	h.handleAuth(mux, "POST", "/v1/workspaces/{wid}/invitations", "Invitar", h.createInvitation)
	h.handleAuth(mux, "GET", "/v1/workspaces/{wid}/invitations", "Invitaciones pendientes", h.listInvitations)
	h.handleAuth(mux, "DELETE", "/v1/workspaces/{wid}/invitations/{iid}", "Revocar invitación", h.revokeInvitation)
	h.handleAuth(mux, "POST", "/v1/invitations/accept", "Aceptar invitación", h.acceptInvitation)
	h.handleAuth(mux, "GET", "/v1/workspaces/{wid}/projects", "Proyectos", h.listProjects)
	h.handleAuth(mux, "POST", "/v1/workspaces/{wid}/projects", "Crear proyecto", h.createProject)
	h.handleAuth(mux, "GET", "/v1/workspaces/{wid}/my-tasks", "Mis tareas", h.myTasks)

	h.handleAuth(mux, "GET", "/v1/projects/{pid}", "Tablero del proyecto", h.getProject)
	h.handleAuth(mux, "PATCH", "/v1/projects/{pid}", "Editar proyecto", h.updateProject)
	h.handleAuth(mux, "DELETE", "/v1/projects/{pid}", "Borrar proyecto", h.deleteProject)
	h.handleAuth(mux, "POST", "/v1/projects/{pid}/columns", "Crear columna", h.createColumn)
	h.handleAuth(mux, "PATCH", "/v1/columns/{cid}", "Editar/reordenar columna", h.updateColumn)
	h.handleAuth(mux, "DELETE", "/v1/columns/{cid}", "Borrar columna", h.deleteColumn)
	h.handleAuth(mux, "POST", "/v1/projects/{pid}/labels", "Crear etiqueta", h.createLabel)
	h.handleAuth(mux, "PATCH", "/v1/labels/{lid}", "Editar etiqueta", h.updateLabel)
	h.handleAuth(mux, "DELETE", "/v1/labels/{lid}", "Borrar etiqueta", h.deleteLabel)

	h.handleAuth(mux, "GET", "/v1/projects/{pid}/tasks", "Tareas con filtros", h.listTasks)
	h.handleAuth(mux, "POST", "/v1/projects/{pid}/tasks", "Crear tarea", h.createTask)
	h.handleAuth(mux, "GET", "/v1/tasks/{tid}", "Ver tarea", h.getTask)
	h.handleAuth(mux, "PATCH", "/v1/tasks/{tid}", "Editar tarea", h.updateTask)
	h.handleAuth(mux, "POST", "/v1/tasks/{tid}/move", "Mover tarea", h.moveTask)
	h.handleAuth(mux, "DELETE", "/v1/tasks/{tid}", "Borrar tarea", h.deleteTask)

	if h.opt.Swagger {
		mux.HandleFunc("GET /swagger/openapi.json", h.openAPI)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { h.problem(w, r, model.ErrNotFound) })
}

// ---- respuestas ----

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type problemBody struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Code   string `json:"code"`
	Detail string `json:"detail,omitempty"`
}

func (h *Handler) problem(w http.ResponseWriter, r *http.Request, err error) {
	var me *model.Error
	if !errors.As(err, &me) {
		h.logger(r.Context()).ErrorContext(r.Context(), "error no controlado", "error", err.Error())
		me = model.ErrInternal
	}
	if me.Status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", `Bearer realm="speedytasks"`)
	}
	w.Header().Set("Content-Type", "application/problem+json; charset=utf-8")
	w.WriteHeader(me.Status)
	_ = json.NewEncoder(w).Encode(problemBody{
		Type: "urn:speedytasks:problem:" + me.Code, Title: me.Title, Status: me.Status, Code: me.Code, Detail: me.Detail,
	})
}

// decode lee un único objeto JSON rechazando campos desconocidos.
func decode(r *http.Request, dst any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return decodeError(err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err != nil {
			if e := decodeError(err); errors.Is(e, model.ErrPayloadTooLarge) {
				return e
			}
		}
		return model.ErrInvalidInput.WithDetail("el cuerpo debe contener un único objeto JSON")
	}
	return nil
}

func decodeError(err error) error {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return model.ErrPayloadTooLarge
	}
	if f, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
		return model.ErrInvalidInput.WithDetail("campo desconocido: " + strings.Trim(f, `"`))
	}
	var te *json.UnmarshalTypeError
	if errors.As(err, &te) && te.Field != "" {
		return model.ErrInvalidInput.WithDetail("tipo no válido en el campo " + te.Field)
	}
	return model.ErrInvalidInput.WithDetail("JSON no válido")
}

// pathID valida un identificador de la ruta; si no es UUID se responde 404.
func pathID(r *http.Request, name string) (string, bool) {
	v := strings.ToLower(r.PathValue(name))
	return v, model.ValidUUID(v)
}

// ---- salud ----

func (h *Handler) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := h.svc.Ping(ctx); err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- OpenAPI mínima (solo si ENABLE_SWAGGER y no production) ----

func (h *Handler) openAPI(w http.ResponseWriter, r *http.Request) {
	paths := map[string]map[string]any{}
	routes := append([]routeInfo(nil), h.routes...)
	sort.Slice(routes, func(i, j int) bool { return routes[i].path < routes[j].path })
	for _, rt := range routes {
		if paths[rt.path] == nil {
			paths[rt.path] = map[string]any{}
		}
		op := map[string]any{
			"summary":   rt.summary,
			"responses": map[string]any{"default": map[string]any{"description": "JSON o application/problem+json"}},
		}
		if rt.auth {
			op["security"] = []map[string][]string{{"bearer": {}}}
		}
		paths[rt.path][strings.ToLower(rt.method)] = op
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"openapi": "3.0.3",
		"info":    map[string]any{"title": "SpeedyTasks API", "version": h.opt.Version},
		"servers": []map[string]string{{"url": "/api"}},
		"paths":   paths,
		"components": map[string]any{"securitySchemes": map[string]any{
			"bearer": map[string]string{"type": "http", "scheme": "bearer", "bearerFormat": "JWT"},
		}},
	})
}
