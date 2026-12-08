package controller

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/speedygo-app2/tasks-api/internal/model"
)

const dateLayout = "2006-01-02"

// CreateTaskInput es el cuerpo de creación de tarea.
type CreateTaskInput struct {
	Title         string   `json:"title"`
	Description   *string  `json:"description"`
	ColumnID      *string  `json:"column_id"`
	Priority      *string  `json:"priority"`
	StartDate     *string  `json:"start_date"`
	DueDate       *string  `json:"due_date"`
	EstimateHours *float64 `json:"estimate_hours"`
	AssigneeIDs   []string `json:"assignee_ids"`
	LabelIDs      []string `json:"label_ids"`
}

// UpdateTaskInput es el cuerpo de edición de tarea. version es obligatorio; null en fechas/estimación las borra.
type UpdateTaskInput struct {
	Title         model.Opt[string]   `json:"title"`
	Description   model.Opt[string]   `json:"description"`
	ColumnID      model.Opt[string]   `json:"column_id"`
	Priority      model.Opt[string]   `json:"priority"`
	StartDate     model.Opt[string]   `json:"start_date"`
	DueDate       model.Opt[string]   `json:"due_date"`
	EstimateHours model.Opt[float64]  `json:"estimate_hours"`
	AssigneeIDs   model.Opt[[]string] `json:"assignee_ids"`
	LabelIDs      model.Opt[[]string] `json:"label_ids"`
	Archived      model.Opt[bool]     `json:"archived"`
	Version       *int                `json:"version"`
}

// MoveTaskInput es el cuerpo de mover tarea. after_task_id null/ausente = primera de la columna.
type MoveTaskInput struct {
	ColumnID    string            `json:"column_id"`
	AfterTaskID model.Opt[string] `json:"after_task_id"`
}

// TaskQuery son los filtros crudos de la lista de tareas (de la query string).
type TaskQuery struct {
	Assignee []string
	Label    []string
	Priority []string
	Column   string
	Due      string
	Q        string
	Archived string
}

func validDate(field, v string) (string, error) {
	t, err := time.Parse(dateLayout, v)
	// PostgreSQL no tiene año 0 (date out of range → 500): se exige año >= 1.
	if err != nil || t.Year() < 1 || t.Format(dateLayout) != v {
		return "", invalid(field + ": fecha no válida (YYYY-MM-DD)")
	}
	return v, nil
}

func validEstimate(v float64) (float64, error) {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 10000 {
		return 0, invalid("estimate_hours: debe estar entre 0 y 10000")
	}
	return math.Round(v*100) / 100, nil
}

func validPriority(v string) (model.Priority, error) {
	p := model.Priority(v)
	if !p.Valid() {
		return "", invalid("priority: debe ser low, medium, high o urgent")
	}
	return p, nil
}

func checkDates(start, due *string) error {
	if start != nil && due != nil && *due < *start {
		return invalid("due_date: no puede ser anterior a start_date")
	}
	return nil
}

func refErr(detail string) error { return model.ErrInvalidReference.WithDetail(detail) }

// projectColumn comprueba que la columna pertenece al proyecto.
func (s *Service) projectColumn(ctx context.Context, projectID, columnID string) (model.Column, error) {
	columnID = strings.ToLower(columnID)
	if !model.ValidUUID(columnID) {
		return model.Column{}, refErr("column_id no pertenece al proyecto")
	}
	c, err := s.repo.GetColumn(ctx, columnID)
	if errors.Is(err, model.ErrNotFound) || (err == nil && c.ProjectID != projectID) {
		return model.Column{}, refErr("column_id no pertenece al proyecto")
	}
	if err != nil {
		return model.Column{}, s.internal(ctx, "get column", err)
	}
	return c, nil
}

func (s *Service) checkAssignees(ctx context.Context, workspaceID string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	ms, err := s.repo.ListMembers(ctx, workspaceID)
	if err != nil {
		return s.internal(ctx, "list members", err)
	}
	set := make(map[string]bool, len(ms))
	for _, m := range ms {
		set[m.User.ID] = true
	}
	for _, id := range ids {
		if !set[id] {
			return refErr("assignee_ids contiene usuarios que no son miembros del espacio de trabajo")
		}
	}
	return nil
}

func (s *Service) checkLabels(ctx context.Context, projectID string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	ls, err := s.repo.ListLabels(ctx, projectID)
	if err != nil {
		return s.internal(ctx, "list labels", err)
	}
	set := make(map[string]bool, len(ls))
	for _, l := range ls {
		set[l.ID] = true
	}
	for _, id := range ids {
		if !set[id] {
			return refErr("label_ids contiene etiquetas de otro proyecto")
		}
	}
	return nil
}

func taskActivity(t model.Task, actor, action string, data map[string]any, now time.Time) model.Activity {
	return model.Activity{WorkspaceID: t.WorkspaceID, ProjectID: strPtr(t.ProjectID), TaskID: strPtr(t.ID), ActorID: actor,
		Action: action, Data: data, CreatedAt: now}
}

// CreateTask crea una tarea al final de la columna (member+).
func (s *Service) CreateTask(ctx context.Context, p Principal, projectID string, in CreateTaskInput) (model.Task, error) {
	proj, _, err := s.projectAccess(ctx, p.UserID, projectID, model.RoleMember)
	if err != nil {
		return model.Task{}, err
	}
	t := model.Task{ID: model.NewID(), ProjectID: proj.ID, WorkspaceID: proj.WorkspaceID, Priority: model.PriorityMedium,
		CreatedBy: p.UserID}
	if t.Title, err = text("title", in.Title, 1, 200); err != nil {
		return model.Task{}, err
	}
	if in.Description != nil {
		if t.Description, err = text("description", *in.Description, 0, 20000); err != nil {
			return model.Task{}, err
		}
	}
	if in.Priority != nil {
		if t.Priority, err = validPriority(*in.Priority); err != nil {
			return model.Task{}, err
		}
	}
	if in.StartDate != nil {
		v, err := validDate("start_date", *in.StartDate)
		if err != nil {
			return model.Task{}, err
		}
		t.StartDate = &v
	}
	if in.DueDate != nil {
		v, err := validDate("due_date", *in.DueDate)
		if err != nil {
			return model.Task{}, err
		}
		t.DueDate = &v
	}
	if err := checkDates(t.StartDate, t.DueDate); err != nil {
		return model.Task{}, err
	}
	if in.EstimateHours != nil {
		v, err := validEstimate(*in.EstimateHours)
		if err != nil {
			return model.Task{}, err
		}
		t.EstimateHours = &v
	}
	assignees, err := uniqueIDs("assignee_ids", in.AssigneeIDs, 10)
	if err != nil {
		return model.Task{}, err
	}
	labels, err := uniqueIDs("label_ids", in.LabelIDs, 20)
	if err != nil {
		return model.Task{}, err
	}
	var col model.Column
	if in.ColumnID != nil {
		if col, err = s.projectColumn(ctx, proj.ID, *in.ColumnID); err != nil {
			return model.Task{}, err
		}
	} else {
		cols, err := s.repo.ListColumns(ctx, proj.ID)
		if err != nil {
			return model.Task{}, s.internal(ctx, "list columns", err)
		}
		if len(cols) == 0 {
			return model.Task{}, refErr("el proyecto no tiene columnas")
		}
		col = cols[0]
	}
	if err := s.checkAssignees(ctx, proj.WorkspaceID, assignees); err != nil {
		return model.Task{}, err
	}
	if err := s.checkLabels(ctx, proj.ID, labels); err != nil {
		return model.Task{}, err
	}
	now := s.now()
	t.ColumnID = col.ID
	t.CreatedAt, t.UpdatedAt = now, now
	if col.IsDone {
		t.CompletedAt = &now
	}
	act := taskActivity(t, p.UserID, "task.created", map[string]any{"column_id": col.ID, "assignee_ids": assignees}, now)
	out, err := s.repo.CreateTask(ctx, t, assignees, labels, act)
	if err != nil {
		return model.Task{}, s.notFoundOrInternal(ctx, "create task", err)
	}
	return out, nil
}

func (s *Service) taskAccess(ctx context.Context, p Principal, taskID string) (model.Task, model.Role, error) {
	if !model.ValidUUID(taskID) {
		return model.Task{}, "", model.ErrNotFound
	}
	t, err := s.repo.GetTask(ctx, taskID)
	if err != nil {
		return t, "", s.notFoundOrInternal(ctx, "get task", err)
	}
	role, err := s.membership(ctx, t.WorkspaceID, p.UserID)
	return t, role, err
}

// GetTask devuelve una tarea (viewer+).
func (s *Service) GetTask(ctx context.Context, p Principal, taskID string) (model.Task, error) {
	t, _, err := s.taskAccess(ctx, p, taskID)
	return t, err
}

// UpdateTask edita una tarea con control de versión optimista (member+).
func (s *Service) UpdateTask(ctx context.Context, p Principal, taskID string, in UpdateTaskInput) (model.Task, error) {
	t, role, err := s.taskAccess(ctx, p, taskID)
	if err != nil {
		return model.Task{}, err
	}
	if err := require(role, model.RoleMember); err != nil {
		return model.Task{}, err
	}
	if in.Version == nil {
		return model.Task{}, invalid("version: obligatorio")
	}
	n := t
	var changed []string
	mark := func(f string) { changed = append(changed, f) }
	notNull := func(f string, o bool) error {
		if o {
			return invalid(f + ": no puede ser null")
		}
		return nil
	}
	if in.Title.Set {
		if err := notNull("title", in.Title.Null); err != nil {
			return model.Task{}, err
		}
		if n.Title, err = text("title", in.Title.Value, 1, 200); err != nil {
			return model.Task{}, err
		}
		if n.Title != t.Title {
			mark("title")
		}
	}
	if in.Description.Set {
		n.Description = ""
		if !in.Description.Null {
			if n.Description, err = text("description", in.Description.Value, 0, 20000); err != nil {
				return model.Task{}, err
			}
		}
		if n.Description != t.Description {
			mark("description")
		}
	}
	if in.Priority.Set {
		if err := notNull("priority", in.Priority.Null); err != nil {
			return model.Task{}, err
		}
		if n.Priority, err = validPriority(in.Priority.Value); err != nil {
			return model.Task{}, err
		}
		if n.Priority != t.Priority {
			mark("priority")
		}
	}
	dateField := func(name string, o model.Opt[string], cur *string) (*string, error) {
		if !o.Set {
			return cur, nil
		}
		if o.Null {
			if cur != nil {
				mark(name)
			}
			return nil, nil
		}
		v, err := validDate(name, o.Value)
		if err != nil {
			return nil, err
		}
		if cur == nil || *cur != v {
			mark(name)
		}
		return &v, nil
	}
	if n.StartDate, err = dateField("start_date", in.StartDate, t.StartDate); err != nil {
		return model.Task{}, err
	}
	if n.DueDate, err = dateField("due_date", in.DueDate, t.DueDate); err != nil {
		return model.Task{}, err
	}
	if err := checkDates(n.StartDate, n.DueDate); err != nil {
		return model.Task{}, err
	}
	if in.EstimateHours.Set {
		if in.EstimateHours.Null {
			n.EstimateHours = nil
		} else {
			v, err := validEstimate(in.EstimateHours.Value)
			if err != nil {
				return model.Task{}, err
			}
			n.EstimateHours = &v
		}
		if (n.EstimateHours == nil) != (t.EstimateHours == nil) ||
			(n.EstimateHours != nil && *n.EstimateHours != *t.EstimateHours) {
			mark("estimate_hours")
		}
	}
	now := s.now()
	if in.ColumnID.Set {
		if err := notNull("column_id", in.ColumnID.Null); err != nil {
			return model.Task{}, err
		}
		col, err := s.projectColumn(ctx, t.ProjectID, in.ColumnID.Value)
		if err != nil {
			return model.Task{}, err
		}
		if col.ID != t.ColumnID {
			n.ColumnID = col.ID
			if col.IsDone {
				if n.CompletedAt == nil {
					n.CompletedAt = &now
				}
			} else {
				n.CompletedAt = nil
			}
			mark("column_id")
		}
	}
	if in.Archived.Set {
		if err := notNull("archived", in.Archived.Null); err != nil {
			return model.Task{}, err
		}
		if in.Archived.Value && t.ArchivedAt == nil {
			n.ArchivedAt = &now
			mark("archived")
		} else if !in.Archived.Value && t.ArchivedAt != nil {
			n.ArchivedAt = nil
			mark("archived")
		}
	}
	var acts []model.Activity
	var assigneesPtr, labelsPtr *[]string
	if in.AssigneeIDs.Set {
		ids, err := uniqueIDs("assignee_ids", in.AssigneeIDs.Value, 10)
		if err != nil {
			return model.Task{}, err
		}
		if err := s.checkAssignees(ctx, t.WorkspaceID, ids); err != nil {
			return model.Task{}, err
		}
		assigneesPtr = &ids
		cur := map[string]bool{}
		for _, a := range t.Assignees {
			cur[a.ID] = true
		}
		next := map[string]bool{}
		for _, id := range ids {
			next[id] = true
			if !cur[id] {
				acts = append(acts, taskActivity(t, p.UserID, "task.assigned", map[string]any{"user_id": id}, now))
			}
		}
		for _, a := range t.Assignees {
			if !next[a.ID] {
				acts = append(acts, taskActivity(t, p.UserID, "task.unassigned", map[string]any{"user_id": a.ID}, now))
			}
		}
	}
	if in.LabelIDs.Set {
		ids, err := uniqueIDs("label_ids", in.LabelIDs.Value, 20)
		if err != nil {
			return model.Task{}, err
		}
		if err := s.checkLabels(ctx, t.ProjectID, ids); err != nil {
			return model.Task{}, err
		}
		labelsPtr = &ids
		mark("label_ids")
	}
	if *in.Version != t.Version {
		return model.Task{}, model.ErrVersionConflict
	}
	if len(changed) > 0 {
		// Sin contenido: solo los nombres de los campos cambiados.
		acts = append([]model.Activity{taskActivity(t, p.UserID, "task.updated", map[string]any{"fields": changed}, now)}, acts...)
	}
	n.UpdatedAt = now
	out, err := s.repo.UpdateTask(ctx, n, *in.Version, assigneesPtr, labelsPtr, acts)
	if err != nil {
		return model.Task{}, s.notFoundOrInternal(ctx, "update task", err)
	}
	return out, nil
}

// MoveTask mueve una tarea a una columna tras after_task_id (member+). No exige versión.
func (s *Service) MoveTask(ctx context.Context, p Principal, taskID string, in MoveTaskInput) (model.Task, error) {
	t, role, err := s.taskAccess(ctx, p, taskID)
	if err != nil {
		return model.Task{}, err
	}
	if err := require(role, model.RoleMember); err != nil {
		return model.Task{}, err
	}
	if in.ColumnID == "" {
		return model.Task{}, invalid("column_id: obligatorio")
	}
	col, err := s.projectColumn(ctx, t.ProjectID, in.ColumnID)
	if err != nil {
		return model.Task{}, err
	}
	var after *string
	if in.AfterTaskID.Set && !in.AfterTaskID.Null {
		id := strings.ToLower(in.AfterTaskID.Value)
		if !model.ValidUUID(id) || id == t.ID {
			return model.Task{}, refErr("after_task_id no está en la columna destino")
		}
		after = &id
	}
	now := s.now()
	act := taskActivity(t, p.UserID, "task.moved", map[string]any{"from": t.ColumnID, "to": col.ID}, now)
	out, err := s.repo.MoveTask(ctx, t.ID, col.ID, after, col.IsDone, now, act)
	if err != nil {
		if errors.Is(err, model.ErrInvalidReference) {
			return model.Task{}, refErr("after_task_id no está en la columna destino")
		}
		return model.Task{}, s.notFoundOrInternal(ctx, "move task", err)
	}
	return out, nil
}

// DeleteTask borra una tarea: admin+ cualquiera; member solo las que creó.
func (s *Service) DeleteTask(ctx context.Context, p Principal, taskID string) error {
	t, role, err := s.taskAccess(ctx, p, taskID)
	if err != nil {
		return err
	}
	if !role.AtLeast(model.RoleAdmin) && !(role == model.RoleMember && t.CreatedBy == p.UserID) {
		return model.ErrForbidden
	}
	act := taskActivity(t, p.UserID, "task.deleted", map[string]any{"number": t.Number}, s.now())
	if err := s.repo.DeleteTask(ctx, t.ID, act); err != nil {
		return s.notFoundOrInternal(ctx, "delete task", err)
	}
	return nil
}

// ListTasks lista las tareas del proyecto con filtros (viewer+).
func (s *Service) ListTasks(ctx context.Context, p Principal, projectID string, q TaskQuery) ([]model.Task, error) {
	proj, _, err := s.projectAccess(ctx, p.UserID, projectID, "")
	if err != nil {
		return nil, err
	}
	f := model.TaskFilter{Limit: MaxTasksList}
	for _, a := range q.Assignee {
		switch a = strings.ToLower(strings.TrimSpace(a)); a {
		case "me":
			f.AssigneeIDs = append(f.AssigneeIDs, p.UserID)
		case "none":
			f.AssigneeNone = true
		default:
			if !model.ValidUUID(a) {
				return nil, invalid("assignee: debe ser me, none o un identificador")
			}
			f.AssigneeIDs = append(f.AssigneeIDs, a)
		}
	}
	for _, l := range q.Label {
		l = strings.ToLower(strings.TrimSpace(l))
		if !model.ValidUUID(l) {
			return nil, invalid("label: identificador no válido")
		}
		f.LabelIDs = append(f.LabelIDs, l)
	}
	for _, pr := range q.Priority {
		v, err := validPriority(strings.TrimSpace(pr))
		if err != nil {
			return nil, err
		}
		f.Priorities = append(f.Priorities, v)
	}
	if q.Column != "" {
		c := strings.ToLower(q.Column)
		if !model.ValidUUID(c) {
			return nil, invalid("column: identificador no válido")
		}
		f.ColumnID = c
	}
	switch q.Due {
	case "", model.DueOverdue, model.DueToday, model.DueWeek, model.DueNone:
		f.Due = q.Due
	default:
		return nil, invalid("due: debe ser overdue, today, week o none")
	}
	today := s.now()
	f.Today = today.Format(dateLayout)
	f.WeekEnd = today.AddDate(0, 0, 6).Format(dateLayout)
	if f.Q, err = text("q", q.Q, 0, 200); err != nil {
		return nil, err
	}
	switch q.Archived {
	case "", "false":
	case "true":
		f.Archived = true
	default:
		return nil, invalid("archived: debe ser true o false")
	}
	ts, err := s.repo.ListTasks(ctx, proj.ID, f)
	if err != nil {
		return nil, s.internal(ctx, "list tasks", err)
	}
	return ts, nil
}

// MyTasks devuelve las tareas asignadas al usuario en el workspace (viewer+).
func (s *Service) MyTasks(ctx context.Context, p Principal, workspaceID string, includeDone bool) ([]model.MyTask, error) {
	if _, err := s.workspaceAccess(ctx, p.UserID, workspaceID, ""); err != nil {
		return nil, err
	}
	ts, err := s.repo.ListMyTasks(ctx, workspaceID, p.UserID, includeDone, MaxMyTasks)
	if err != nil {
		return nil, s.internal(ctx, "my tasks", err)
	}
	return ts, nil
}
