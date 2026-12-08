package controller

import (
	"context"
	"errors"
	"strings"

	"github.com/speedygo-app2/tasks-api/internal/model"
)

// DefaultProjectColor es el color por defecto de un proyecto.
const DefaultProjectColor = "#4F46E5"

// ListProjects devuelve los proyectos del workspace (viewer+).
func (s *Service) ListProjects(ctx context.Context, p Principal, workspaceID string, includeArchived bool) ([]model.ProjectSummary, error) {
	if _, err := s.workspaceAccess(ctx, p.UserID, workspaceID, ""); err != nil {
		return nil, err
	}
	ps, err := s.repo.ListProjects(ctx, workspaceID, includeArchived)
	if err != nil {
		return nil, s.internal(ctx, "list projects", err)
	}
	return ps, nil
}

// CreateProjectInput es el cuerpo de creación de proyecto.
type CreateProjectInput struct {
	Name        string  `json:"name"`
	Key         string  `json:"key"`
	Description *string `json:"description"`
	Color       *string `json:"color"`
}

// CreateProject crea un proyecto con las 4 columnas por defecto (admin+).
func (s *Service) CreateProject(ctx context.Context, p Principal, workspaceID string, in CreateProjectInput) (model.Project, error) {
	if _, err := s.workspaceAccess(ctx, p.UserID, workspaceID, model.RoleAdmin); err != nil {
		return model.Project{}, err
	}
	name, err := text("name", in.Name, 1, 80)
	if err != nil {
		return model.Project{}, err
	}
	key := strings.ToUpper(strings.TrimSpace(in.Key))
	if !keyRe.MatchString(key) {
		return model.Project{}, invalid("key: 2 a 6 caracteres A-Z o 0-9, empezando por letra")
	}
	desc := ""
	if in.Description != nil {
		if desc, err = text("description", *in.Description, 0, 2000); err != nil {
			return model.Project{}, err
		}
	}
	color := DefaultProjectColor
	if in.Color != nil {
		if color, err = validColor("color", *in.Color); err != nil {
			return model.Project{}, err
		}
	}
	now := s.now()
	proj := model.Project{ID: model.NewID(), WorkspaceID: workspaceID, Key: key, Name: name, Description: desc,
		Color: color, NextTaskNumber: 1, CreatedBy: p.UserID, CreatedAt: now, UpdatedAt: now}
	defaults := []struct {
		name string
		done bool
	}{{"Por hacer", false}, {"En curso", false}, {"En revisión", false}, {"Hecho", true}}
	cols := make([]model.Column, len(defaults))
	for i, d := range defaults {
		cols[i] = model.Column{ID: model.NewID(), ProjectID: proj.ID, Name: d.name, Position: float64(i+1) * 1000,
			IsDone: d.done, CreatedAt: now}
	}
	act := model.Activity{WorkspaceID: workspaceID, ProjectID: strPtr(proj.ID), ActorID: p.UserID, Action: "project.created",
		Data: map[string]any{"key": key, "name": name}, CreatedAt: now}
	if err := s.repo.CreateProject(ctx, proj, cols, act); err != nil {
		return model.Project{}, s.internal(ctx, "create project", err)
	}
	return proj, nil
}

// Board es todo lo que necesita el tablero.
type Board struct {
	Project model.Project          `json:"project"`
	Columns []model.Column         `json:"columns"`
	Labels  []model.Label          `json:"labels"`
	Members []model.MemberWithUser `json:"members"`
	Role    model.Role             `json:"role"`
}

// GetProject devuelve proyecto, columnas, etiquetas y miembros (viewer+).
func (s *Service) GetProject(ctx context.Context, p Principal, projectID string) (Board, error) {
	proj, role, err := s.projectAccess(ctx, p.UserID, projectID, "")
	if err != nil {
		return Board{}, err
	}
	cols, err := s.repo.ListColumns(ctx, proj.ID)
	if err != nil {
		return Board{}, s.internal(ctx, "list columns", err)
	}
	labels, err := s.repo.ListLabels(ctx, proj.ID)
	if err != nil {
		return Board{}, s.internal(ctx, "list labels", err)
	}
	members, err := s.repo.ListMembers(ctx, proj.WorkspaceID)
	if err != nil {
		return Board{}, s.internal(ctx, "list members", err)
	}
	return Board{Project: proj, Columns: cols, Labels: labels, Members: members, Role: role}, nil
}

// UpdateProjectInput es el cuerpo de edición de proyecto.
type UpdateProjectInput struct {
	Name        model.Opt[string] `json:"name"`
	Description model.Opt[string] `json:"description"`
	Color       model.Opt[string] `json:"color"`
	Archived    model.Opt[bool]   `json:"archived"`
}

// UpdateProject edita o archiva un proyecto (admin+).
func (s *Service) UpdateProject(ctx context.Context, p Principal, projectID string, in UpdateProjectInput) (model.Project, error) {
	proj, _, err := s.projectAccess(ctx, p.UserID, projectID, model.RoleAdmin)
	if err != nil {
		return model.Project{}, err
	}
	if in.Name.Set {
		if in.Name.Null {
			return model.Project{}, invalid("name: no puede ser null")
		}
		if proj.Name, err = text("name", in.Name.Value, 1, 80); err != nil {
			return model.Project{}, err
		}
	}
	if in.Description.Set {
		proj.Description = ""
		if !in.Description.Null {
			if proj.Description, err = text("description", in.Description.Value, 0, 2000); err != nil {
				return model.Project{}, err
			}
		}
	}
	if in.Color.Set {
		if in.Color.Null {
			proj.Color = DefaultProjectColor
		} else if proj.Color, err = validColor("color", in.Color.Value); err != nil {
			return model.Project{}, err
		}
	}
	now := s.now()
	if in.Archived.Set {
		if in.Archived.Null {
			return model.Project{}, invalid("archived: no puede ser null")
		}
		if in.Archived.Value && proj.ArchivedAt == nil {
			proj.ArchivedAt = &now
		} else if !in.Archived.Value {
			proj.ArchivedAt = nil
		}
	}
	proj.Archived = proj.ArchivedAt != nil
	proj.UpdatedAt = now
	if err := s.repo.UpdateProject(ctx, proj); err != nil {
		return model.Project{}, s.notFoundOrInternal(ctx, "update project", err)
	}
	return proj, nil
}

// DeleteProject borra un proyecto y su contenido (admin+).
func (s *Service) DeleteProject(ctx context.Context, p Principal, projectID string) error {
	if _, _, err := s.projectAccess(ctx, p.UserID, projectID, model.RoleAdmin); err != nil {
		return err
	}
	if err := s.repo.DeleteProject(ctx, projectID); err != nil {
		return s.notFoundOrInternal(ctx, "delete project", err)
	}
	return nil
}

// ---- columnas ----

// CreateColumnInput es el cuerpo de creación de columna.
type CreateColumnInput struct {
	Name   string `json:"name"`
	IsDone *bool  `json:"is_done"`
}

// CreateColumn añade una columna al final (admin+, máx. 20).
func (s *Service) CreateColumn(ctx context.Context, p Principal, projectID string, in CreateColumnInput) (model.Column, error) {
	proj, _, err := s.projectAccess(ctx, p.UserID, projectID, model.RoleAdmin)
	if err != nil {
		return model.Column{}, err
	}
	name, err := text("name", in.Name, 1, 40)
	if err != nil {
		return model.Column{}, err
	}
	c := model.Column{ID: model.NewID(), ProjectID: proj.ID, Name: name, IsDone: in.IsDone != nil && *in.IsDone, CreatedAt: s.now()}
	c, err = s.repo.CreateColumn(ctx, c, MaxColumns)
	if err != nil {
		if errors.Is(err, model.ErrLimitReached) {
			return model.Column{}, model.ErrLimitReached.WithDetail("máximo 20 columnas por proyecto")
		}
		return model.Column{}, s.notFoundOrInternal(ctx, "create column", err)
	}
	return c, nil
}

// columnAccess carga columna → proyecto → membresía.
func (s *Service) columnAccess(ctx context.Context, p Principal, columnID string, min model.Role) (model.Column, model.Project, error) {
	if !model.ValidUUID(columnID) {
		return model.Column{}, model.Project{}, model.ErrNotFound
	}
	c, err := s.repo.GetColumn(ctx, columnID)
	if err != nil {
		return c, model.Project{}, s.notFoundOrInternal(ctx, "get column", err)
	}
	proj, _, err := s.projectAccess(ctx, p.UserID, c.ProjectID, min)
	return c, proj, err
}

// UpdateColumnInput es el cuerpo de edición de columna. after_column_id null = primera.
type UpdateColumnInput struct {
	Name          model.Opt[string] `json:"name"`
	IsDone        model.Opt[bool]   `json:"is_done"`
	AfterColumnID model.Opt[string] `json:"after_column_id"`
}

// UpdateColumn renombra, marca como "hecho" o reordena una columna (admin+).
func (s *Service) UpdateColumn(ctx context.Context, p Principal, columnID string, in UpdateColumnInput) (model.Column, error) {
	c, _, err := s.columnAccess(ctx, p, columnID, model.RoleAdmin)
	if err != nil {
		return model.Column{}, err
	}
	if in.Name.Set {
		if in.Name.Null {
			return model.Column{}, invalid("name: no puede ser null")
		}
		if c.Name, err = text("name", in.Name.Value, 1, 40); err != nil {
			return model.Column{}, err
		}
	}
	if in.IsDone.Set {
		if in.IsDone.Null {
			return model.Column{}, invalid("is_done: no puede ser null")
		}
		c.IsDone = in.IsDone.Value
	}
	var after *string
	if in.AfterColumnID.Set && !in.AfterColumnID.Null {
		id := strings.ToLower(in.AfterColumnID.Value)
		if !model.ValidUUID(id) || id == c.ID {
			return model.Column{}, model.ErrInvalidReference.WithDetail("after_column_id no pertenece al proyecto")
		}
		after = &id
	}
	out, err := s.repo.UpdateColumn(ctx, c, in.AfterColumnID.Set, after, s.now())
	if err != nil {
		return model.Column{}, s.notFoundOrInternal(ctx, "update column", err)
	}
	return out, nil
}

// DeleteColumn borra una columna sin tareas activas que no sea la única (admin+).
func (s *Service) DeleteColumn(ctx context.Context, p Principal, columnID string) error {
	if _, _, err := s.columnAccess(ctx, p, columnID, model.RoleAdmin); err != nil {
		return err
	}
	if err := s.repo.DeleteColumn(ctx, columnID); err != nil {
		return s.notFoundOrInternal(ctx, "delete column", err)
	}
	return nil
}

// ---- etiquetas ----

// LabelInput es el cuerpo de creación de etiqueta.
type LabelInput struct {
	Name  string `json:"name"`
	Color string `json:"color"`
}

// CreateLabel crea una etiqueta (member+, máx. 100 por proyecto).
func (s *Service) CreateLabel(ctx context.Context, p Principal, projectID string, in LabelInput) (model.Label, error) {
	proj, _, err := s.projectAccess(ctx, p.UserID, projectID, model.RoleMember)
	if err != nil {
		return model.Label{}, err
	}
	name, err := text("name", in.Name, 1, 30)
	if err != nil {
		return model.Label{}, err
	}
	color, err := validColor("color", in.Color)
	if err != nil {
		return model.Label{}, err
	}
	l := model.Label{ID: model.NewID(), ProjectID: proj.ID, Name: name, Color: color, CreatedAt: s.now()}
	if err := s.repo.CreateLabel(ctx, l, MaxLabels); err != nil {
		if errors.Is(err, model.ErrLimitReached) {
			return model.Label{}, model.ErrLimitReached.WithDetail("máximo 100 etiquetas por proyecto")
		}
		return model.Label{}, s.notFoundOrInternal(ctx, "create label", err)
	}
	return l, nil
}

func (s *Service) labelAccess(ctx context.Context, p Principal, labelID string, min model.Role) (model.Label, error) {
	if !model.ValidUUID(labelID) {
		return model.Label{}, model.ErrNotFound
	}
	l, err := s.repo.GetLabel(ctx, labelID)
	if err != nil {
		return l, s.notFoundOrInternal(ctx, "get label", err)
	}
	_, _, err = s.projectAccess(ctx, p.UserID, l.ProjectID, min)
	return l, err
}

// UpdateLabelInput es el cuerpo de edición de etiqueta.
type UpdateLabelInput struct {
	Name  model.Opt[string] `json:"name"`
	Color model.Opt[string] `json:"color"`
}

// UpdateLabel edita una etiqueta (member+).
func (s *Service) UpdateLabel(ctx context.Context, p Principal, labelID string, in UpdateLabelInput) (model.Label, error) {
	l, err := s.labelAccess(ctx, p, labelID, model.RoleMember)
	if err != nil {
		return model.Label{}, err
	}
	if in.Name.Set {
		if in.Name.Null {
			return model.Label{}, invalid("name: no puede ser null")
		}
		if l.Name, err = text("name", in.Name.Value, 1, 30); err != nil {
			return model.Label{}, err
		}
	}
	if in.Color.Set {
		if in.Color.Null {
			return model.Label{}, invalid("color: no puede ser null")
		}
		if l.Color, err = validColor("color", in.Color.Value); err != nil {
			return model.Label{}, err
		}
	}
	if err := s.repo.UpdateLabel(ctx, l); err != nil {
		return model.Label{}, s.notFoundOrInternal(ctx, "update label", err)
	}
	return l, nil
}

// DeleteLabel borra la etiqueta y la quita de las tareas (member+).
func (s *Service) DeleteLabel(ctx context.Context, p Principal, labelID string) error {
	if _, err := s.labelAccess(ctx, p, labelID, model.RoleMember); err != nil {
		return err
	}
	if err := s.repo.DeleteLabel(ctx, labelID, s.now()); err != nil {
		return s.notFoundOrInternal(ctx, "delete label", err)
	}
	return nil
}
