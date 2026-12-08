// Package memory implementa repository.Repository en memoria. SOLO para pruebas.
package memory

import (
	"bytes"
	"context"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/speedygo-app2/tasks-api/internal/model"
	"github.com/speedygo-app2/tasks-api/internal/repository"
)

type taskRec struct {
	t         model.Task
	assignees []string
	labels    []string
}

// Repo es un repositorio en memoria protegido por un único mutex (cada método es atómico).
type Repo struct {
	mu          sync.Mutex
	users       map[string]model.User
	sessions    map[string]model.Session
	workspaces  map[string]model.Workspace
	members     map[string]map[string]model.Member
	invitations map[string]model.Invitation
	projects    map[string]model.Project
	columns     map[string]model.Column
	labels      map[string]model.Label
	tasks       map[string]*taskRec
	activity    []model.Activity
}

var _ repository.Repository = (*Repo)(nil)

// New crea un repositorio vacío.
func New() *Repo {
	return &Repo{
		users:       map[string]model.User{},
		sessions:    map[string]model.Session{},
		workspaces:  map[string]model.Workspace{},
		members:     map[string]map[string]model.Member{},
		invitations: map[string]model.Invitation{},
		projects:    map[string]model.Project{},
		columns:     map[string]model.Column{},
		labels:      map[string]model.Label{},
		tasks:       map[string]*taskRec{},
	}
}

// Activities devuelve una copia del registro de actividad (para pruebas).
func (r *Repo) Activities() []model.Activity {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]model.Activity(nil), r.activity...)
}

func (r *Repo) Ping(context.Context) error { return nil }

// ---- usuarios ----

func (r *Repo) UpsertGoogleUser(_ context.Context, u model.User) (model.User, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, ex := range r.users {
		if ex.GoogleSub == u.GoogleSub {
			ex.Email, ex.Name, ex.AvatarURL, ex.LastLoginAt = u.Email, u.Name, u.AvatarURL, u.LastLoginAt
			r.users[id] = ex
			return ex, nil
		}
	}
	for _, ex := range r.users {
		if strings.EqualFold(ex.Email, u.Email) {
			return model.User{}, model.ErrInternal.WithDetail("correo duplicado")
		}
	}
	u.LastLoginAt = u.CreatedAt
	r.users[u.ID] = u
	return u, nil
}

func (r *Repo) GetUser(_ context.Context, id string) (model.User, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	u, ok := r.users[id]
	if !ok {
		return model.User{}, model.ErrNotFound
	}
	return u, nil
}

// ---- sesiones ----

func (r *Repo) CreateSession(_ context.Context, s model.Session) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sessions[s.ID] = s
	return nil
}

func (r *Repo) GetSession(_ context.Context, id string) (model.Session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[id]
	if !ok {
		return model.Session{}, model.ErrNotFound
	}
	return s, nil
}

func (r *Repo) RotateSession(_ context.Context, id string, currentHash, newHash []byte, refreshedAt, expiresAt time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[id]
	if !ok || s.RevokedAt != nil || !bytes.Equal(s.RefreshHash, currentHash) {
		return model.ErrNotFound
	}
	s.PreviousRefreshHash = s.RefreshHash
	s.RefreshHash = newHash
	s.RefreshedAt = refreshedAt
	s.ExpiresAt = expiresAt
	r.sessions[id] = s
	return nil
}

func (r *Repo) RevokeSession(_ context.Context, id string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[id]
	if ok && s.RevokedAt == nil {
		s.RevokedAt = &at
		r.sessions[id] = s
	}
	return nil
}

// ---- workspaces ----

func (r *Repo) CreateWorkspace(_ context.Context, w model.Workspace, owner model.Member) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.workspaces[w.ID] = w
	r.members[w.ID] = map[string]model.Member{owner.UserID: owner}
	return nil
}

func (r *Repo) ListUserWorkspaces(_ context.Context, userID string) ([]model.WorkspaceWithRole, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []model.WorkspaceWithRole{}
	for wid, ms := range r.members {
		if m, ok := ms[userID]; ok {
			w := r.workspaces[wid]
			out = append(out, model.WorkspaceWithRole{ID: w.ID, Name: w.Name, Role: m.Role, CreatedAt: w.CreatedAt})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (r *Repo) GetWorkspace(_ context.Context, id string) (model.Workspace, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	w, ok := r.workspaces[id]
	if !ok {
		return model.Workspace{}, model.ErrNotFound
	}
	return w, nil
}

func (r *Repo) UpdateWorkspace(_ context.Context, w model.Workspace) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.workspaces[w.ID]; !ok {
		return model.ErrNotFound
	}
	r.workspaces[w.ID] = w
	return nil
}

func (r *Repo) DeleteWorkspace(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.workspaces[id]; !ok {
		return model.ErrNotFound
	}
	delete(r.workspaces, id)
	delete(r.members, id)
	for iid, inv := range r.invitations {
		if inv.WorkspaceID == id {
			delete(r.invitations, iid)
		}
	}
	for pid, p := range r.projects {
		if p.WorkspaceID == id {
			r.deleteProjectLocked(pid)
		}
	}
	return nil
}

func (r *Repo) GetMember(_ context.Context, workspaceID, userID string) (model.Member, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, ok := r.members[workspaceID][userID]
	if !ok {
		return model.Member{}, model.ErrNotFound
	}
	return m, nil
}

func (r *Repo) ListMembers(_ context.Context, workspaceID string) ([]model.MemberWithUser, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []model.MemberWithUser{}
	for uid, m := range r.members[workspaceID] {
		u := r.users[uid]
		out = append(out, model.MemberWithUser{
			User: model.MemberUser{ID: u.ID, Name: u.Name, Email: u.Email, AvatarURL: u.AvatarURL},
			Role: m.Role, JoinedAt: m.JoinedAt,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].User.Name != out[j].User.Name {
			return out[i].User.Name < out[j].User.Name
		}
		return out[i].User.ID < out[j].User.ID
	})
	return out, nil
}

func (r *Repo) CountMembers(_ context.Context, workspaceID string) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.members[workspaceID]), nil
}

func (r *Repo) IsMemberEmail(_ context.Context, workspaceID, email string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for uid := range r.members[workspaceID] {
		if strings.EqualFold(r.users[uid].Email, email) {
			return true, nil
		}
	}
	return false, nil
}

func (r *Repo) ownersLocked(workspaceID string) int {
	n := 0
	for _, m := range r.members[workspaceID] {
		if m.Role == model.RoleOwner {
			n++
		}
	}
	return n
}

func (r *Repo) ChangeMemberRole(_ context.Context, workspaceID, userID string, role model.Role, act model.Activity) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, ok := r.members[workspaceID][userID]
	if !ok {
		return model.ErrNotFound
	}
	if m.Role == model.RoleOwner && role != model.RoleOwner && r.ownersLocked(workspaceID) <= 1 {
		return model.ErrLastOwner
	}
	m.Role = role
	r.members[workspaceID][userID] = m
	r.activity = append(r.activity, act)
	return nil
}

func (r *Repo) RemoveMember(_ context.Context, workspaceID, userID string, act model.Activity) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, ok := r.members[workspaceID][userID]
	if !ok {
		return model.ErrNotFound
	}
	if m.Role == model.RoleOwner && r.ownersLocked(workspaceID) <= 1 {
		return model.ErrLastOwner
	}
	delete(r.members[workspaceID], userID)
	for _, tr := range r.tasks {
		if r.projects[tr.t.ProjectID].WorkspaceID == workspaceID {
			tr.assignees = without(tr.assignees, userID)
		}
	}
	r.activity = append(r.activity, act)
	return nil
}

// ---- invitaciones ----

func (r *Repo) CreateInvitation(_ context.Context, inv model.Invitation, now time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, ex := range r.invitations {
		if ex.WorkspaceID == inv.WorkspaceID && strings.EqualFold(ex.Email, inv.Email) && ex.AcceptedAt == nil && ex.RevokedAt == nil {
			t := now
			ex.RevokedAt = &t
			r.invitations[id] = ex
		}
	}
	r.invitations[inv.ID] = inv
	return nil
}

func (r *Repo) ListPendingInvitations(_ context.Context, workspaceID string, now time.Time) ([]model.Invitation, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []model.Invitation{}
	for _, inv := range r.invitations {
		if inv.WorkspaceID == workspaceID && inv.Pending(now) {
			out = append(out, inv)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (r *Repo) GetInvitation(_ context.Context, id string) (model.Invitation, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	inv, ok := r.invitations[id]
	if !ok {
		return model.Invitation{}, model.ErrNotFound
	}
	return inv, nil
}

func (r *Repo) GetInvitationByTokenHash(_ context.Context, hash []byte) (model.Invitation, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, inv := range r.invitations {
		if bytes.Equal(inv.TokenHash, hash) {
			return inv, nil
		}
	}
	return model.Invitation{}, model.ErrNotFound
}

func (r *Repo) RevokeInvitation(_ context.Context, id string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	inv, ok := r.invitations[id]
	if !ok {
		return model.ErrNotFound
	}
	if inv.AcceptedAt == nil && inv.RevokedAt == nil {
		inv.RevokedAt = &at
		r.invitations[id] = inv
	}
	return nil
}

func (r *Repo) AcceptInvitation(_ context.Context, invitationID, userID string, now time.Time) (model.Member, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	inv, ok := r.invitations[invitationID]
	if !ok || !inv.Pending(now) {
		return model.Member{}, model.ErrInvitationNotFound
	}
	if _, ok := r.workspaces[inv.WorkspaceID]; !ok {
		return model.Member{}, model.ErrInvitationNotFound
	}
	inv.AcceptedAt = &now
	uid := userID
	inv.AcceptedBy = &uid
	r.invitations[invitationID] = inv
	if m, ok := r.members[inv.WorkspaceID][userID]; ok {
		return m, nil
	}
	m := model.Member{WorkspaceID: inv.WorkspaceID, UserID: userID, Role: inv.Role, JoinedAt: now}
	r.members[inv.WorkspaceID][userID] = m
	r.activity = append(r.activity, model.Activity{WorkspaceID: inv.WorkspaceID, ActorID: userID, Action: "member.joined",
		Data: map[string]any{"user_id": userID, "role": string(inv.Role)}, CreatedAt: now})
	return m, nil
}

// ---- proyectos ----

func (r *Repo) CreateProject(_ context.Context, p model.Project, cols []model.Column, act model.Activity) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, ex := range r.projects {
		if ex.WorkspaceID == p.WorkspaceID && ex.Key == p.Key {
			return model.ErrDuplicateKey
		}
	}
	p.NextTaskNumber = 1
	r.projects[p.ID] = p
	for _, c := range cols {
		r.columns[c.ID] = c
	}
	r.activity = append(r.activity, act)
	return nil
}

func (r *Repo) GetProject(_ context.Context, id string) (model.Project, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.projects[id]
	if !ok {
		return model.Project{}, model.ErrNotFound
	}
	p.Archived = p.ArchivedAt != nil
	return p, nil
}

func (r *Repo) ListProjects(_ context.Context, workspaceID string, includeArchived bool) ([]model.ProjectSummary, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []model.ProjectSummary{}
	for _, p := range r.projects {
		if p.WorkspaceID != workspaceID || (!includeArchived && p.ArchivedAt != nil) {
			continue
		}
		p.Archived = p.ArchivedAt != nil
		s := model.ProjectSummary{Project: p}
		for _, tr := range r.tasks {
			if tr.t.ProjectID == p.ID && tr.t.ArchivedAt == nil {
				s.TaskCount++
				if tr.t.CompletedAt == nil {
					s.OpenTaskCount++
				}
			}
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (r *Repo) UpdateProject(_ context.Context, p model.Project) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	ex, ok := r.projects[p.ID]
	if !ok {
		return model.ErrNotFound
	}
	p.NextTaskNumber = ex.NextTaskNumber
	r.projects[p.ID] = p
	return nil
}

func (r *Repo) DeleteProject(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.projects[id]; !ok {
		return model.ErrNotFound
	}
	r.deleteProjectLocked(id)
	return nil
}

func (r *Repo) deleteProjectLocked(id string) {
	delete(r.projects, id)
	for cid, c := range r.columns {
		if c.ProjectID == id {
			delete(r.columns, cid)
		}
	}
	for lid, l := range r.labels {
		if l.ProjectID == id {
			delete(r.labels, lid)
		}
	}
	for tid, tr := range r.tasks {
		if tr.t.ProjectID == id {
			delete(r.tasks, tid)
		}
	}
}

// ---- columnas ----

func (r *Repo) columnsLocked(projectID string) []model.Column {
	out := []model.Column{}
	for _, c := range r.columns {
		if c.ProjectID == projectID {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Position != out[j].Position {
			return out[i].Position < out[j].Position
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (r *Repo) ListColumns(_ context.Context, projectID string) ([]model.Column, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.columnsLocked(projectID), nil
}

func (r *Repo) GetColumn(_ context.Context, id string) (model.Column, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.columns[id]
	if !ok {
		return model.Column{}, model.ErrNotFound
	}
	return c, nil
}

func (r *Repo) CreateColumn(_ context.Context, c model.Column, max int) (model.Column, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cols := r.columnsLocked(c.ProjectID)
	if len(cols) >= max {
		return model.Column{}, model.ErrLimitReached
	}
	c.Position = repository.PositionStep
	if len(cols) > 0 {
		c.Position = cols[len(cols)-1].Position + repository.PositionStep
	}
	r.columns[c.ID] = c
	return c, nil
}

func (r *Repo) UpdateColumn(_ context.Context, c model.Column, reorder bool, afterID *string, now time.Time) (model.Column, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur, ok := r.columns[c.ID]
	if !ok {
		return model.Column{}, model.ErrNotFound
	}
	c.ProjectID, c.CreatedAt, c.Position = cur.ProjectID, cur.CreatedAt, cur.Position
	if reorder {
		others := []model.Column{}
		for _, o := range r.columnsLocked(cur.ProjectID) {
			if o.ID != c.ID {
				others = append(others, o)
			}
		}
		pos := func() (float64, bool, error) {
			pos := make([]float64, len(others))
			ids := make([]string, len(others))
			for i, o := range others {
				pos[i], ids[i] = o.Position, o.ID
			}
			return placeAfter(ids, pos, afterID)
		}
		p, renumber, err := pos()
		if err != nil {
			return model.Column{}, err
		}
		if renumber {
			for i := range others {
				others[i].Position = float64(i+1) * repository.PositionStep
				r.columns[others[i].ID] = others[i]
			}
			p, _, _ = pos()
		}
		c.Position = p
	}
	r.columns[c.ID] = c
	if c.IsDone != cur.IsDone {
		for _, tr := range r.tasks {
			if tr.t.ColumnID == c.ID {
				tr.t.CompletedAt = completedAt(c.IsDone, tr.t.CompletedAt, now)
				tr.t.Version++
				tr.t.UpdatedAt = now
			}
		}
	}
	return c, nil
}

func (r *Repo) DeleteColumn(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.columns[id]
	if !ok {
		return model.ErrNotFound
	}
	cols := r.columnsLocked(c.ProjectID)
	if len(cols) <= 1 {
		return model.ErrLastColumn
	}
	for _, tr := range r.tasks {
		if tr.t.ColumnID == id && tr.t.ArchivedAt == nil {
			return model.ErrColumnNotEmpty
		}
	}
	var target model.Column
	for _, o := range cols {
		if o.ID != id {
			target = o
			break
		}
	}
	maxPos := 0.0
	for _, tr := range r.tasks {
		if tr.t.ColumnID == target.ID && tr.t.Position > maxPos {
			maxPos = tr.t.Position
		}
	}
	for _, tr := range r.sortedTasksLocked(id) {
		maxPos += repository.PositionStep
		tr.t.ColumnID, tr.t.Position = target.ID, maxPos
	}
	delete(r.columns, id)
	return nil
}

// ---- etiquetas ----

func (r *Repo) ListLabels(_ context.Context, projectID string) ([]model.Label, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []model.Label{}
	for _, l := range r.labels {
		if l.ProjectID == projectID {
			out = append(out, l)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (r *Repo) GetLabel(_ context.Context, id string) (model.Label, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	l, ok := r.labels[id]
	if !ok {
		return model.Label{}, model.ErrNotFound
	}
	return l, nil
}

func (r *Repo) labelConflictLocked(l model.Label) bool {
	for _, ex := range r.labels {
		if ex.ID != l.ID && ex.ProjectID == l.ProjectID && strings.EqualFold(ex.Name, l.Name) {
			return true
		}
	}
	return false
}

func (r *Repo) CreateLabel(_ context.Context, l model.Label, max int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, ex := range r.labels {
		if ex.ProjectID == l.ProjectID {
			n++
		}
	}
	if n >= max {
		return model.ErrLimitReached
	}
	if r.labelConflictLocked(l) {
		return model.ErrDuplicateLabel
	}
	r.labels[l.ID] = l
	return nil
}

func (r *Repo) UpdateLabel(_ context.Context, l model.Label) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.labels[l.ID]; !ok {
		return model.ErrNotFound
	}
	if r.labelConflictLocked(l) {
		return model.ErrDuplicateLabel
	}
	r.labels[l.ID] = l
	return nil
}

func (r *Repo) DeleteLabel(_ context.Context, id string, now time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.labels[id]; !ok {
		return model.ErrNotFound
	}
	delete(r.labels, id)
	for _, tr := range r.tasks {
		if contains(tr.labels, id) {
			tr.labels = without(tr.labels, id)
			tr.t.Version++
			tr.t.UpdatedAt = now
		}
	}
	return nil
}

// ---- tareas ----

func (r *Repo) viewLocked(tr *taskRec) model.Task {
	t := tr.t
	p := r.projects[t.ProjectID]
	t.WorkspaceID = p.WorkspaceID
	t.Key = p.Key + "-" + strconv.Itoa(t.Number)
	t.Archived = t.ArchivedAt != nil
	t.Assignees = []model.UserRef{}
	for _, uid := range tr.assignees {
		u := r.users[uid]
		t.Assignees = append(t.Assignees, model.UserRef{ID: u.ID, Name: u.Name, AvatarURL: u.AvatarURL})
	}
	sort.Slice(t.Assignees, func(i, j int) bool { return t.Assignees[i].Name < t.Assignees[j].Name })
	t.Labels = []model.LabelRef{}
	for _, lid := range tr.labels {
		l := r.labels[lid]
		t.Labels = append(t.Labels, model.LabelRef{ID: l.ID, Name: l.Name, Color: l.Color})
	}
	sort.Slice(t.Labels, func(i, j int) bool { return t.Labels[i].Name < t.Labels[j].Name })
	return t
}

func (r *Repo) sortedTasksLocked(columnID string) []*taskRec {
	out := []*taskRec{}
	for _, tr := range r.tasks {
		if tr.t.ColumnID == columnID {
			out = append(out, tr)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].t.Position != out[j].t.Position {
			return out[i].t.Position < out[j].t.Position
		}
		return out[i].t.ID < out[j].t.ID
	})
	return out
}

func (r *Repo) CreateTask(_ context.Context, t model.Task, assigneeIDs, labelIDs []string, act model.Activity) (model.Task, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.projects[t.ProjectID]
	if !ok {
		return model.Task{}, model.ErrNotFound
	}
	t.Number = p.NextTaskNumber
	p.NextTaskNumber++
	r.projects[p.ID] = p
	col := r.sortedTasksLocked(t.ColumnID)
	t.Position = repository.PositionStep
	if len(col) > 0 {
		t.Position = col[len(col)-1].t.Position + repository.PositionStep
	}
	t.Version = 1
	tr := &taskRec{t: t, assignees: append([]string(nil), assigneeIDs...), labels: append([]string(nil), labelIDs...)}
	r.tasks[t.ID] = tr
	r.activity = append(r.activity, act)
	return r.viewLocked(tr), nil
}

func (r *Repo) GetTask(_ context.Context, id string) (model.Task, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	tr, ok := r.tasks[id]
	if !ok {
		return model.Task{}, model.ErrNotFound
	}
	return r.viewLocked(tr), nil
}

func (r *Repo) ListTasks(_ context.Context, projectID string, f model.TaskFilter) ([]model.Task, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	type row struct {
		colPos float64
		t      model.Task
	}
	rows := []row{}
	q := strings.ToLower(f.Q)
	for _, tr := range r.tasks {
		t := tr.t
		if t.ProjectID != projectID || (t.ArchivedAt != nil) != f.Archived {
			continue
		}
		if f.ColumnID != "" && t.ColumnID != f.ColumnID {
			continue
		}
		if len(f.AssigneeIDs) > 0 || f.AssigneeNone {
			match := f.AssigneeNone && len(tr.assignees) == 0
			for _, a := range tr.assignees {
				if contains(f.AssigneeIDs, a) {
					match = true
				}
			}
			if !match {
				continue
			}
		}
		if len(f.LabelIDs) > 0 {
			match := false
			for _, l := range tr.labels {
				if contains(f.LabelIDs, l) {
					match = true
				}
			}
			if !match {
				continue
			}
		}
		if len(f.Priorities) > 0 {
			match := false
			for _, p := range f.Priorities {
				if p == t.Priority {
					match = true
				}
			}
			if !match {
				continue
			}
		}
		switch f.Due {
		case model.DueOverdue:
			if t.DueDate == nil || *t.DueDate >= f.Today || t.CompletedAt != nil {
				continue
			}
		case model.DueToday:
			if t.DueDate == nil || *t.DueDate != f.Today {
				continue
			}
		case model.DueWeek:
			if t.DueDate == nil || *t.DueDate < f.Today || *t.DueDate > f.WeekEnd {
				continue
			}
		case model.DueNone:
			if t.DueDate != nil {
				continue
			}
		}
		if q != "" && !strings.Contains(strings.ToLower(t.Title), q) {
			continue
		}
		rows = append(rows, row{colPos: r.columns[t.ColumnID].Position, t: r.viewLocked(tr)})
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.colPos != b.colPos {
			return a.colPos < b.colPos
		}
		if a.t.ColumnID != b.t.ColumnID {
			return a.t.ColumnID < b.t.ColumnID
		}
		if a.t.Position != b.t.Position {
			return a.t.Position < b.t.Position
		}
		return a.t.Number < b.t.Number
	})
	out := []model.Task{}
	for i, rw := range rows {
		if f.Limit > 0 && i >= f.Limit {
			break
		}
		out = append(out, rw.t)
	}
	return out, nil
}

func (r *Repo) UpdateTask(_ context.Context, t model.Task, expectedVersion int, assigneeIDs, labelIDs *[]string, acts []model.Activity) (model.Task, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	tr, ok := r.tasks[t.ID]
	if !ok {
		return model.Task{}, model.ErrNotFound
	}
	if tr.t.Version != expectedVersion {
		return model.Task{}, model.ErrVersionConflict
	}
	cur := tr.t
	n := cur
	n.ColumnID, n.Title, n.Description, n.Priority = t.ColumnID, t.Title, t.Description, t.Priority
	n.StartDate, n.DueDate, n.EstimateHours = t.StartDate, t.DueDate, t.EstimateHours
	n.CompletedAt, n.ArchivedAt, n.UpdatedAt = t.CompletedAt, t.ArchivedAt, t.UpdatedAt
	if n.ColumnID != cur.ColumnID {
		col := r.sortedTasksLocked(n.ColumnID)
		n.Position = repository.PositionStep
		if len(col) > 0 {
			n.Position = col[len(col)-1].t.Position + repository.PositionStep
		}
	}
	n.Version = cur.Version + 1
	tr.t = n
	if assigneeIDs != nil {
		tr.assignees = append([]string(nil), (*assigneeIDs)...)
	}
	if labelIDs != nil {
		tr.labels = append([]string(nil), (*labelIDs)...)
	}
	r.activity = append(r.activity, acts...)
	return r.viewLocked(tr), nil
}

func (r *Repo) MoveTask(_ context.Context, taskID, columnID string, afterID *string, done bool, now time.Time, act model.Activity) (model.Task, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	tr, ok := r.tasks[taskID]
	if !ok {
		return model.Task{}, model.ErrNotFound
	}
	others := []*taskRec{}
	for _, o := range r.sortedTasksLocked(columnID) {
		if o.t.ID != taskID {
			others = append(others, o)
		}
	}
	place := func() (float64, bool, error) {
		ids := make([]string, len(others))
		pos := make([]float64, len(others))
		for i, o := range others {
			ids[i], pos[i] = o.t.ID, o.t.Position
		}
		return placeAfter(ids, pos, afterID)
	}
	p, renumber, err := place()
	if err != nil {
		return model.Task{}, err
	}
	if renumber {
		for i, o := range others {
			o.t.Position = float64(i+1) * repository.PositionStep
		}
		p, _, _ = place()
	}
	tr.t.ColumnID = columnID
	tr.t.Position = p
	tr.t.CompletedAt = completedAt(done, tr.t.CompletedAt, now)
	tr.t.UpdatedAt = now
	tr.t.Version++
	r.activity = append(r.activity, act)
	return r.viewLocked(tr), nil
}

func (r *Repo) DeleteTask(_ context.Context, id string, act model.Activity) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.tasks[id]; !ok {
		return model.ErrNotFound
	}
	delete(r.tasks, id)
	r.activity = append(r.activity, act)
	return nil
}

func (r *Repo) ListMyTasks(_ context.Context, workspaceID, userID string, includeDone bool, limit int) ([]model.MyTask, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []model.MyTask{}
	for _, tr := range r.tasks {
		p := r.projects[tr.t.ProjectID]
		if p.WorkspaceID != workspaceID || p.ArchivedAt != nil || tr.t.ArchivedAt != nil || !contains(tr.assignees, userID) {
			continue
		}
		if !includeDone && tr.t.CompletedAt != nil {
			continue
		}
		out = append(out, model.MyTask{
			Task:       r.viewLocked(tr),
			Project:    model.ProjectRef{ID: p.ID, Key: p.Key, Name: p.Name, Color: p.Color},
			ColumnName: r.columns[tr.t.ColumnID].Name,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.DueDate == nil) != (b.DueDate == nil) {
			return a.DueDate != nil
		}
		if a.DueDate != nil && *a.DueDate != *b.DueDate {
			return *a.DueDate < *b.DueDate
		}
		if a.Project.Key != b.Project.Key {
			return a.Project.Key < b.Project.Key
		}
		return a.Number < b.Number
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ---- utilidades ----

// placeAfter calcula la posición tras afterID dentro de una lista ordenada (ids/pos).
func placeAfter(ids []string, pos []float64, afterID *string) (float64, bool, error) {
	if afterID == nil {
		if len(pos) == 0 {
			p, _ := repository.PositionAfter(nil, nil)
			return p, false, nil
		}
		p, _ := repository.PositionAfter(nil, &pos[0])
		return p, false, nil
	}
	for i, id := range ids {
		if id == *afterID {
			var next *float64
			if i+1 < len(pos) {
				next = &pos[i+1]
			}
			p, renumber := repository.PositionAfter(&pos[i], next)
			return p, renumber, nil
		}
	}
	return 0, false, model.ErrInvalidReference
}

func completedAt(done bool, cur *time.Time, now time.Time) *time.Time {
	if !done {
		return nil
	}
	if cur != nil {
		return cur
	}
	t := now
	return &t
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func without(s []string, v string) []string {
	out := s[:0:0]
	for _, x := range s {
		if x != v {
			out = append(out, x)
		}
	}
	return out
}
