// Package repository define el almacenamiento de SpeedyTasks.
//
// Las implementaciones devuelven errores de model (ErrNotFound, ErrLastOwner, ...) para los casos
// de negocio y deben ejecutar de forma atómica cada método que modifica varias filas.
package repository

import (
	"context"
	"time"

	"github.com/speedygo-app2/tasks-api/internal/model"
)

// Repository es el contrato de persistencia usado por el controller.
type Repository interface {
	Ping(ctx context.Context) error

	// Usuarios
	UpsertGoogleUser(ctx context.Context, u model.User) (model.User, error)
	GetUser(ctx context.Context, id string) (model.User, error)

	// Sesiones
	CreateSession(ctx context.Context, s model.Session) error
	GetSession(ctx context.Context, id string) (model.Session, error)
	// RotateSession sustituye refresh_hash solo si sigue siendo currentHash y la sesión no está revocada;
	// si no, ErrNotFound.
	RotateSession(ctx context.Context, id string, currentHash, newHash []byte, refreshedAt, expiresAt time.Time) error
	RevokeSession(ctx context.Context, id string, at time.Time) error

	// Workspaces y miembros
	CreateWorkspace(ctx context.Context, w model.Workspace, owner model.Member) error
	ListUserWorkspaces(ctx context.Context, userID string) ([]model.WorkspaceWithRole, error)
	GetWorkspace(ctx context.Context, id string) (model.Workspace, error)
	UpdateWorkspace(ctx context.Context, w model.Workspace) error
	DeleteWorkspace(ctx context.Context, id string) error
	GetMember(ctx context.Context, workspaceID, userID string) (model.Member, error)
	ListMembers(ctx context.Context, workspaceID string) ([]model.MemberWithUser, error)
	CountMembers(ctx context.Context, workspaceID string) (int, error)
	IsMemberEmail(ctx context.Context, workspaceID, email string) (bool, error)
	// ChangeMemberRole bloquea el workspace y devuelve ErrLastOwner si se degradaría al último owner.
	ChangeMemberRole(ctx context.Context, workspaceID, userID string, role model.Role, act model.Activity) error
	// RemoveMember bloquea el workspace, aplica la regla del último owner y quita al usuario
	// de los responsables de las tareas del workspace.
	RemoveMember(ctx context.Context, workspaceID, userID string, act model.Activity) error

	// Invitaciones
	// CreateInvitation revoca las invitaciones pendientes del mismo correo (sin mayúsculas) y crea la nueva.
	CreateInvitation(ctx context.Context, inv model.Invitation, now time.Time) error
	ListPendingInvitations(ctx context.Context, workspaceID string, now time.Time) ([]model.Invitation, error)
	GetInvitation(ctx context.Context, id string) (model.Invitation, error)
	GetInvitationByTokenHash(ctx context.Context, hash []byte) (model.Invitation, error)
	RevokeInvitation(ctx context.Context, id string, at time.Time) error
	// AcceptInvitation marca la invitación como aceptada (si sigue pendiente; si no ErrInvitationNotFound)
	// y añade al usuario como miembro si no lo era. Devuelve la membresía resultante.
	AcceptInvitation(ctx context.Context, invitationID, userID string, now time.Time) (model.Member, error)

	// Proyectos
	CreateProject(ctx context.Context, p model.Project, cols []model.Column, act model.Activity) error
	GetProject(ctx context.Context, id string) (model.Project, error)
	ListProjects(ctx context.Context, workspaceID string, includeArchived bool) ([]model.ProjectSummary, error)
	UpdateProject(ctx context.Context, p model.Project) error
	DeleteProject(ctx context.Context, id string) error

	// Columnas
	ListColumns(ctx context.Context, projectID string) ([]model.Column, error)
	GetColumn(ctx context.Context, id string) (model.Column, error)
	// CreateColumn la añade al final; ErrLimitReached si el proyecto ya tiene max columnas.
	CreateColumn(ctx context.Context, c model.Column, max int) (model.Column, error)
	// UpdateColumn cambia nombre/is_done; si reorder, la coloca tras afterID (nil = primera).
	// Si is_done cambia, ajusta completed_at de sus tareas.
	UpdateColumn(ctx context.Context, c model.Column, reorder bool, afterID *string, now time.Time) (model.Column, error)
	// DeleteColumn: ErrLastColumn / ErrColumnNotEmpty; las tareas archivadas pasan a la primera columna restante.
	DeleteColumn(ctx context.Context, id string) error

	// Etiquetas
	ListLabels(ctx context.Context, projectID string) ([]model.Label, error)
	GetLabel(ctx context.Context, id string) (model.Label, error)
	CreateLabel(ctx context.Context, l model.Label, max int) error
	UpdateLabel(ctx context.Context, l model.Label) error
	DeleteLabel(ctx context.Context, id string, now time.Time) error

	// Tareas
	// CreateTask asigna number (incremento atómico de next_task_number) y position (final de la columna).
	CreateTask(ctx context.Context, t model.Task, assigneeIDs, labelIDs []string, act model.Activity) (model.Task, error)
	GetTask(ctx context.Context, id string) (model.Task, error)
	ListTasks(ctx context.Context, projectID string, f model.TaskFilter) ([]model.Task, error)
	// UpdateTask guarda t si la versión actual es expectedVersion (si no ErrVersionConflict), incrementa
	// version. Si cambia la columna, la tarea va al final de la nueva. assigneeIDs/labelIDs nil = sin cambios.
	UpdateTask(ctx context.Context, t model.Task, expectedVersion int, assigneeIDs, labelIDs *[]string, acts []model.Activity) (model.Task, error)
	// MoveTask coloca la tarea en columnID tras afterID (nil = primera), renumerando si el hueco es < 1e-6.
	// done indica si la columna destino es "hecho" (fija o limpia completed_at).
	MoveTask(ctx context.Context, taskID, columnID string, afterID *string, done bool, now time.Time, act model.Activity) (model.Task, error)
	DeleteTask(ctx context.Context, id string, act model.Activity) error
	ListMyTasks(ctx context.Context, workspaceID, userID string, includeDone bool, limit int) ([]model.MyTask, error)
}

// PositionStep es la separación por defecto entre posiciones.
const PositionStep = 1000.0

// MinGap es el hueco mínimo antes de renumerar.
const MinGap = 1e-6

// PositionAfter calcula la posición entre prev y next (cualquiera puede faltar: sin prev = antes del
// primero, sin next = al final). Devuelve renumber=true si el hueco es menor que MinGap.
func PositionAfter(prev, next *float64) (pos float64, renumber bool) {
	switch {
	case prev == nil && next == nil:
		return PositionStep, false
	case prev == nil:
		return *next - PositionStep, false
	case next == nil:
		return *prev + PositionStep, false
	}
	if *next-*prev < MinGap {
		return 0, true
	}
	return (*prev + *next) / 2, false
}
