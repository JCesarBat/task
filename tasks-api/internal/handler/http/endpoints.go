package httphandler

import (
	"errors"
	"net/http"

	"github.com/speedygo-app2/tasks-api/internal/controller"
	"github.com/speedygo-app2/tasks-api/internal/model"
)

// ---- cookies ----

func (h *Handler) setCookie(w http.ResponseWriter, name, value, path string, maxAge int, sameSite http.SameSite) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: path, MaxAge: maxAge,
		HttpOnly: true, Secure: h.opt.CookieSecure, SameSite: sameSite,
	})
}

func (h *Handler) oauthCookiePath() string { return h.opt.CookiePath + "/google" }

func (h *Handler) setRefreshCookie(w http.ResponseWriter, token string) {
	h.setCookie(w, CookieRefresh, token, h.opt.CookiePath, int(h.opt.RefreshTTL.Seconds()), http.SameSiteStrictMode)
}

func (h *Handler) clearRefreshCookie(w http.ResponseWriter) {
	h.setCookie(w, CookieRefresh, "", h.opt.CookiePath, -1, http.SameSiteStrictMode)
}

func cookieValue(r *http.Request, name string) string {
	c, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	return c.Value
}

func csrfOK(r *http.Request) bool { return r.Header.Get(CSRFHeader) == CSRFValue }

// ---- auth ----

func (h *Handler) googleStart(w http.ResponseWriter, r *http.Request) {
	authURL, cookie, err := h.svc.BeginGoogleLogin(r.URL.Query().Get("return_to"))
	if err != nil {
		h.problem(w, r, err)
		return
	}
	h.setCookie(w, CookieOAuth, cookie, h.oauthCookiePath(), oauthCookieLife, http.SameSiteLaxMode)
	http.Redirect(w, r, authURL, http.StatusFound)
}

func (h *Handler) googleCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	stateCookie := cookieValue(r, CookieOAuth)
	h.setCookie(w, CookieOAuth, "", h.oauthCookiePath(), -1, http.SameSiteLaxMode)
	res := h.svc.FinishGoogleLogin(r.Context(), stateCookie, q.Get("state"), q.Get("code"))
	if res.RefreshToken != "" {
		h.setRefreshCookie(w, res.RefreshToken)
	}
	http.Redirect(w, r, res.RedirectURL, http.StatusFound)
}

func (h *Handler) refresh(w http.ResponseWriter, r *http.Request) {
	if !csrfOK(r) {
		h.problem(w, r, model.ErrCSRF)
		return
	}
	token := cookieValue(r, CookieRefresh)
	if token == "" {
		h.clearRefreshCookie(w)
		h.problem(w, r, model.ErrInvalidSession)
		return
	}
	resp, newToken, err := h.svc.Refresh(r.Context(), token)
	if err != nil {
		if errors.Is(err, model.ErrInvalidSession) {
			h.clearRefreshCookie(w)
		}
		h.problem(w, r, err)
		return
	}
	h.setRefreshCookie(w, newToken)
	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) logout(w http.ResponseWriter, r *http.Request) {
	if !csrfOK(r) {
		h.problem(w, r, model.ErrCSRF)
		return
	}
	if token := cookieValue(r, CookieRefresh); token != "" {
		if err := h.svc.Logout(r.Context(), token); err != nil {
			h.problem(w, r, err)
			return
		}
	}
	h.clearRefreshCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) devLogin(w http.ResponseWriter, r *http.Request) {
	var in controller.DevLoginInput
	if err := decode(r, &in); err != nil {
		h.problem(w, r, err)
		return
	}
	resp, token, err := h.svc.DevLogin(r.Context(), in)
	if err != nil {
		h.problem(w, r, err)
		return
	}
	h.setRefreshCookie(w, token)
	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) me(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	u, err := h.svc.Me(r.Context(), p)
	respond(h, w, r, http.StatusOK, u, err)
}

// respond escribe v con status o el problema correspondiente.
func respond[T any](h *Handler, w http.ResponseWriter, r *http.Request, status int, v T, err error) {
	if err != nil {
		h.problem(w, r, err)
		return
	}
	writeJSON(w, status, v)
}

func (h *Handler) noContent(w http.ResponseWriter, r *http.Request, err error) {
	if err != nil {
		h.problem(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// withID extrae y valida un id de la ruta (404 si no es UUID).
func (h *Handler) withID(w http.ResponseWriter, r *http.Request, name string) (string, bool) {
	id, ok := pathID(r, name)
	if !ok {
		h.problem(w, r, model.ErrNotFound)
	}
	return id, ok
}

// body decodifica el cuerpo; si falla responde el problema.
func body[T any](h *Handler, w http.ResponseWriter, r *http.Request) (T, bool) {
	var in T
	if err := decode(r, &in); err != nil {
		h.problem(w, r, err)
		return in, false
	}
	return in, true
}

// ---- workspaces ----

func (h *Handler) listWorkspaces(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	ws, err := h.svc.ListWorkspaces(r.Context(), p)
	respond(h, w, r, http.StatusOK, ws, err)
}

func (h *Handler) createWorkspace(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	in, ok := body[controller.WorkspaceInput](h, w, r)
	if !ok {
		return
	}
	ws, err := h.svc.CreateWorkspace(r.Context(), p, in)
	respond(h, w, r, http.StatusCreated, ws, err)
}

func (h *Handler) getWorkspace(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	wid, ok := h.withID(w, r, "wid")
	if !ok {
		return
	}
	ws, err := h.svc.GetWorkspace(r.Context(), p, wid)
	respond(h, w, r, http.StatusOK, ws, err)
}

func (h *Handler) renameWorkspace(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	wid, ok := h.withID(w, r, "wid")
	if !ok {
		return
	}
	in, ok := body[controller.WorkspaceInput](h, w, r)
	if !ok {
		return
	}
	ws, err := h.svc.RenameWorkspace(r.Context(), p, wid, in)
	respond(h, w, r, http.StatusOK, ws, err)
}

func (h *Handler) deleteWorkspace(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	wid, ok := h.withID(w, r, "wid")
	if !ok {
		return
	}
	h.noContent(w, r, h.svc.DeleteWorkspace(r.Context(), p, wid))
}

func (h *Handler) listMembers(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	wid, ok := h.withID(w, r, "wid")
	if !ok {
		return
	}
	ms, err := h.svc.ListMembers(r.Context(), p, wid)
	respond(h, w, r, http.StatusOK, ms, err)
}

func (h *Handler) changeRole(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	wid, ok := h.withID(w, r, "wid")
	if !ok {
		return
	}
	uid, ok := h.withID(w, r, "uid")
	if !ok {
		return
	}
	in, ok := body[controller.RoleInput](h, w, r)
	if !ok {
		return
	}
	m, err := h.svc.ChangeMemberRole(r.Context(), p, wid, uid, in)
	respond(h, w, r, http.StatusOK, m, err)
}

func (h *Handler) removeMember(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	wid, ok := h.withID(w, r, "wid")
	if !ok {
		return
	}
	uid, ok := h.withID(w, r, "uid")
	if !ok {
		return
	}
	h.noContent(w, r, h.svc.RemoveMember(r.Context(), p, wid, uid))
}

func (h *Handler) createInvitation(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	wid, ok := h.withID(w, r, "wid")
	if !ok {
		return
	}
	in, ok := body[controller.InvitationInput](h, w, r)
	if !ok {
		return
	}
	inv, err := h.svc.CreateInvitation(r.Context(), p, wid, in)
	respond(h, w, r, http.StatusCreated, inv, err)
}

func (h *Handler) listInvitations(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	wid, ok := h.withID(w, r, "wid")
	if !ok {
		return
	}
	invs, err := h.svc.ListInvitations(r.Context(), p, wid)
	respond(h, w, r, http.StatusOK, invs, err)
}

func (h *Handler) revokeInvitation(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	wid, ok := h.withID(w, r, "wid")
	if !ok {
		return
	}
	iid, ok := h.withID(w, r, "iid")
	if !ok {
		return
	}
	h.noContent(w, r, h.svc.RevokeInvitation(r.Context(), p, wid, iid))
}

func (h *Handler) acceptInvitation(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	in, ok := body[controller.AcceptInput](h, w, r)
	if !ok {
		return
	}
	res, err := h.svc.AcceptInvitation(r.Context(), p, in)
	respond(h, w, r, http.StatusOK, res, err)
}

// ---- proyectos ----

func boolQuery(r *http.Request, name string) (bool, error) {
	switch r.URL.Query().Get(name) {
	case "", "false", "0":
		return false, nil
	case "true", "1":
		return true, nil
	}
	return false, model.ErrInvalidInput.WithDetail(name + ": debe ser true o false")
}

func (h *Handler) listProjects(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	wid, ok := h.withID(w, r, "wid")
	if !ok {
		return
	}
	inc, err := boolQuery(r, "include_archived")
	if err != nil {
		h.problem(w, r, err)
		return
	}
	ps, err := h.svc.ListProjects(r.Context(), p, wid, inc)
	respond(h, w, r, http.StatusOK, ps, err)
}

func (h *Handler) createProject(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	wid, ok := h.withID(w, r, "wid")
	if !ok {
		return
	}
	in, ok := body[controller.CreateProjectInput](h, w, r)
	if !ok {
		return
	}
	proj, err := h.svc.CreateProject(r.Context(), p, wid, in)
	respond(h, w, r, http.StatusCreated, proj, err)
}

func (h *Handler) myTasks(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	wid, ok := h.withID(w, r, "wid")
	if !ok {
		return
	}
	inc, err := boolQuery(r, "include_done")
	if err != nil {
		h.problem(w, r, err)
		return
	}
	ts, err := h.svc.MyTasks(r.Context(), p, wid, inc)
	respond(h, w, r, http.StatusOK, ts, err)
}

func (h *Handler) getProject(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	pid, ok := h.withID(w, r, "pid")
	if !ok {
		return
	}
	b, err := h.svc.GetProject(r.Context(), p, pid)
	respond(h, w, r, http.StatusOK, b, err)
}

func (h *Handler) updateProject(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	pid, ok := h.withID(w, r, "pid")
	if !ok {
		return
	}
	in, ok := body[controller.UpdateProjectInput](h, w, r)
	if !ok {
		return
	}
	proj, err := h.svc.UpdateProject(r.Context(), p, pid, in)
	respond(h, w, r, http.StatusOK, proj, err)
}

func (h *Handler) deleteProject(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	pid, ok := h.withID(w, r, "pid")
	if !ok {
		return
	}
	h.noContent(w, r, h.svc.DeleteProject(r.Context(), p, pid))
}

// ---- columnas ----

func (h *Handler) createColumn(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	pid, ok := h.withID(w, r, "pid")
	if !ok {
		return
	}
	in, ok := body[controller.CreateColumnInput](h, w, r)
	if !ok {
		return
	}
	c, err := h.svc.CreateColumn(r.Context(), p, pid, in)
	respond(h, w, r, http.StatusCreated, c, err)
}

func (h *Handler) updateColumn(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	cid, ok := h.withID(w, r, "cid")
	if !ok {
		return
	}
	in, ok := body[controller.UpdateColumnInput](h, w, r)
	if !ok {
		return
	}
	c, err := h.svc.UpdateColumn(r.Context(), p, cid, in)
	respond(h, w, r, http.StatusOK, c, err)
}

func (h *Handler) deleteColumn(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	cid, ok := h.withID(w, r, "cid")
	if !ok {
		return
	}
	h.noContent(w, r, h.svc.DeleteColumn(r.Context(), p, cid))
}

// ---- etiquetas ----

func (h *Handler) createLabel(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	pid, ok := h.withID(w, r, "pid")
	if !ok {
		return
	}
	in, ok := body[controller.LabelInput](h, w, r)
	if !ok {
		return
	}
	l, err := h.svc.CreateLabel(r.Context(), p, pid, in)
	respond(h, w, r, http.StatusCreated, l, err)
}

func (h *Handler) updateLabel(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	lid, ok := h.withID(w, r, "lid")
	if !ok {
		return
	}
	in, ok := body[controller.UpdateLabelInput](h, w, r)
	if !ok {
		return
	}
	l, err := h.svc.UpdateLabel(r.Context(), p, lid, in)
	respond(h, w, r, http.StatusOK, l, err)
}

func (h *Handler) deleteLabel(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	lid, ok := h.withID(w, r, "lid")
	if !ok {
		return
	}
	h.noContent(w, r, h.svc.DeleteLabel(r.Context(), p, lid))
}

// ---- tareas ----

func (h *Handler) listTasks(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	pid, ok := h.withID(w, r, "pid")
	if !ok {
		return
	}
	q := r.URL.Query()
	ts, err := h.svc.ListTasks(r.Context(), p, pid, controller.TaskQuery{
		Assignee: q["assignee"], Label: q["label"], Priority: q["priority"],
		Column: q.Get("column"), Due: q.Get("due"), Q: q.Get("q"), Archived: q.Get("archived"),
	})
	respond(h, w, r, http.StatusOK, ts, err)
}

func (h *Handler) createTask(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	pid, ok := h.withID(w, r, "pid")
	if !ok {
		return
	}
	in, ok := body[controller.CreateTaskInput](h, w, r)
	if !ok {
		return
	}
	t, err := h.svc.CreateTask(r.Context(), p, pid, in)
	respond(h, w, r, http.StatusCreated, t, err)
}

func (h *Handler) getTask(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	tid, ok := h.withID(w, r, "tid")
	if !ok {
		return
	}
	t, err := h.svc.GetTask(r.Context(), p, tid)
	respond(h, w, r, http.StatusOK, t, err)
}

func (h *Handler) updateTask(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	tid, ok := h.withID(w, r, "tid")
	if !ok {
		return
	}
	in, ok := body[controller.UpdateTaskInput](h, w, r)
	if !ok {
		return
	}
	t, err := h.svc.UpdateTask(r.Context(), p, tid, in)
	respond(h, w, r, http.StatusOK, t, err)
}

func (h *Handler) moveTask(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	tid, ok := h.withID(w, r, "tid")
	if !ok {
		return
	}
	in, ok := body[controller.MoveTaskInput](h, w, r)
	if !ok {
		return
	}
	t, err := h.svc.MoveTask(r.Context(), p, tid, in)
	respond(h, w, r, http.StatusOK, t, err)
}

func (h *Handler) deleteTask(w http.ResponseWriter, r *http.Request, p controller.Principal) {
	tid, ok := h.withID(w, r, "tid")
	if !ok {
		return
	}
	h.noContent(w, r, h.svc.DeleteTask(r.Context(), p, tid))
}
