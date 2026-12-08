// Package model contiene los tipos de dominio de SpeedyTasks.
package model

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"time"
)

// Role es el rol de un usuario dentro de un workspace.
type Role string

const (
	RoleOwner  Role = "owner"
	RoleAdmin  Role = "admin"
	RoleMember Role = "member"
	RoleViewer Role = "viewer"
)

// Rank devuelve el nivel del rol (0 si no es válido).
func (r Role) Rank() int {
	switch r {
	case RoleViewer:
		return 1
	case RoleMember:
		return 2
	case RoleAdmin:
		return 3
	case RoleOwner:
		return 4
	}
	return 0
}

// Valid indica si el rol existe.
func (r Role) Valid() bool { return r.Rank() > 0 }

// AtLeast indica si r tiene al menos el nivel de min.
func (r Role) AtLeast(min Role) bool { return r.Valid() && r.Rank() >= min.Rank() }

// Priority es la prioridad de una tarea.
type Priority string

const (
	PriorityLow    Priority = "low"
	PriorityMedium Priority = "medium"
	PriorityHigh   Priority = "high"
	PriorityUrgent Priority = "urgent"
)

// Valid indica si la prioridad existe.
func (p Priority) Valid() bool {
	switch p {
	case PriorityLow, PriorityMedium, PriorityHigh, PriorityUrgent:
		return true
	}
	return false
}

// User es una cuenta.
type User struct {
	ID          string    `json:"id"`
	GoogleSub   string    `json:"-"`
	Email       string    `json:"email"`
	Name        string    `json:"name"`
	AvatarURL   string    `json:"avatar_url"`
	CreatedAt   time.Time `json:"created_at"`
	LastLoginAt time.Time `json:"last_login_at"`
}

// UserRef es la vista mínima de un usuario en una tarea.
type UserRef struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	AvatarURL string `json:"avatar_url"`
}

// MemberUser es la vista de un usuario en la lista de miembros.
type MemberUser struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Email     string `json:"email"`
	AvatarURL string `json:"avatar_url"`
}

// Session es una sesión con refresh token rotativo.
type Session struct {
	ID                  string
	UserID              string
	RefreshHash         []byte
	PreviousRefreshHash []byte
	CreatedAt           time.Time
	RefreshedAt         time.Time
	ExpiresAt           time.Time
	MaxExpiresAt        time.Time
	RevokedAt           *time.Time
}

// Workspace es un espacio de trabajo.
type Workspace struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	CreatedBy string    `json:"-"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"-"`
}

// WorkspaceWithRole es un workspace visto por un miembro.
type WorkspaceWithRole struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Role      Role      `json:"role"`
	CreatedAt time.Time `json:"created_at"`
}

// WorkspaceDetail añade el número de miembros.
type WorkspaceDetail struct {
	WorkspaceWithRole
	MemberCount int `json:"member_count"`
}

// Member es una membresía.
type Member struct {
	WorkspaceID string
	UserID      string
	Role        Role
	JoinedAt    time.Time
}

// MemberWithUser es un miembro con sus datos de usuario.
type MemberWithUser struct {
	User     MemberUser `json:"user"`
	Role     Role       `json:"role"`
	JoinedAt time.Time  `json:"joined_at"`
}

// Invitation es una invitación a un workspace.
type Invitation struct {
	ID          string     `json:"id"`
	WorkspaceID string     `json:"workspace_id"`
	Email       string     `json:"email"`
	Role        Role       `json:"role"`
	TokenHash   []byte     `json:"-"`
	InvitedBy   string     `json:"invited_by"`
	CreatedAt   time.Time  `json:"created_at"`
	ExpiresAt   time.Time  `json:"expires_at"`
	AcceptedAt  *time.Time `json:"-"`
	AcceptedBy  *string    `json:"-"`
	RevokedAt   *time.Time `json:"-"`
}

// Pending indica si la invitación puede aceptarse en now.
func (i Invitation) Pending(now time.Time) bool {
	return i.AcceptedAt == nil && i.RevokedAt == nil && now.Before(i.ExpiresAt)
}

// Project es un proyecto (tablero).
type Project struct {
	ID             string     `json:"id"`
	WorkspaceID    string     `json:"workspace_id"`
	Key            string     `json:"key"`
	Name           string     `json:"name"`
	Description    string     `json:"description"`
	Color          string     `json:"color"`
	NextTaskNumber int        `json:"-"`
	Archived       bool       `json:"archived"`
	ArchivedAt     *time.Time `json:"-"`
	CreatedBy      string     `json:"created_by"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

// ProjectSummary es un proyecto con contadores.
type ProjectSummary struct {
	Project
	TaskCount     int `json:"task_count"`
	OpenTaskCount int `json:"open_task_count"`
}

// ProjectRef es la vista mínima de un proyecto.
type ProjectRef struct {
	ID    string `json:"id"`
	Key   string `json:"key"`
	Name  string `json:"name"`
	Color string `json:"color"`
}

// Column es una columna del tablero.
type Column struct {
	ID        string    `json:"id"`
	ProjectID string    `json:"project_id"`
	Name      string    `json:"name"`
	Position  float64   `json:"position"`
	IsDone    bool      `json:"is_done"`
	CreatedAt time.Time `json:"created_at"`
}

// Label es una etiqueta de proyecto.
type Label struct {
	ID        string    `json:"id"`
	ProjectID string    `json:"project_id"`
	Name      string    `json:"name"`
	Color     string    `json:"color"`
	CreatedAt time.Time `json:"created_at"`
}

// LabelRef es la vista mínima de una etiqueta.
type LabelRef struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Color string `json:"color"`
}

// Task es una tarea. StartDate y DueDate van como YYYY-MM-DD.
type Task struct {
	ID            string     `json:"id"`
	ProjectID     string     `json:"project_id"`
	WorkspaceID   string     `json:"-"`
	Key           string     `json:"key"`
	Number        int        `json:"number"`
	ColumnID      string     `json:"column_id"`
	Title         string     `json:"title"`
	Description   string     `json:"description"`
	Priority      Priority   `json:"priority"`
	StartDate     *string    `json:"start_date"`
	DueDate       *string    `json:"due_date"`
	EstimateHours *float64   `json:"estimate_hours"`
	Position      float64    `json:"position"`
	CompletedAt   *time.Time `json:"completed_at"`
	Archived      bool       `json:"archived"`
	ArchivedAt    *time.Time `json:"-"`
	Assignees     []UserRef  `json:"assignees"`
	Labels        []LabelRef `json:"labels"`
	CreatedBy     string     `json:"created_by"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	Version       int        `json:"version"`
}

// MyTask es una tarea en "Mis tareas".
type MyTask struct {
	Task
	Project    ProjectRef `json:"project"`
	ColumnName string     `json:"column_name"`
}

// Due filtros de vencimiento.
const (
	DueOverdue = "overdue"
	DueToday   = "today"
	DueWeek    = "week"
	DueNone    = "none"
)

// TaskFilter son los filtros ya resueltos de la lista de tareas (AND entre grupos, OR dentro).
type TaskFilter struct {
	AssigneeIDs  []string
	AssigneeNone bool
	LabelIDs     []string
	ColumnID     string
	Priorities   []Priority
	Due          string // "", overdue, today, week, none
	Today        string // YYYY-MM-DD (UTC)
	WeekEnd      string // YYYY-MM-DD, Today+6
	Q            string
	Archived     bool
	Limit        int
}

// Activity es una entrada del registro de actividad.
type Activity struct {
	WorkspaceID string
	ProjectID   *string
	TaskID      *string
	ActorID     string
	Action      string
	Data        map[string]any
	CreatedAt   time.Time
}

// Opt distingue entre campo ausente, null explícito y valor en un PATCH JSON.
type Opt[T any] struct {
	Set   bool
	Null  bool
	Value T
}

// UnmarshalJSON implementa json.Unmarshaler.
func (o *Opt[T]) UnmarshalJSON(b []byte) error {
	o.Set = true
	if string(b) == "null" {
		o.Null = true
		return nil
	}
	return json.Unmarshal(b, &o.Value)
}

// NewID genera un UUID v4.
func NewID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// ValidUUID comprueba el formato canónico 8-4-4-4-12 (hex, sin mayúsculas obligatorias).
func ValidUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < 36; i++ {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				return false
			}
		}
	}
	return true
}
