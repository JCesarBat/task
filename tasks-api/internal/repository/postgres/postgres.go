// Package postgres implementa repository.Repository con PostgreSQL 16 (pgx v5).
//
// Los UUID se envían como texto; los arrays de UUID se pasan como text[] y se convierten en SQL
// ($n::text[]::uuid[]). Las fechas se leen con to_char(..., 'YYYY-MM-DD') y numeric como float8.
package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speedygo-app2/tasks-api/internal/model"
	"github.com/speedygo-app2/tasks-api/internal/repository"
)

type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Repo es el repositorio PostgreSQL.
type Repo struct {
	pool *pgxpool.Pool
}

var _ repository.Repository = (*Repo)(nil)

// New crea el repositorio sobre un pool existente.
func New(pool *pgxpool.Pool) *Repo { return &Repo{pool: pool} }

func (r *Repo) Ping(ctx context.Context) error { return r.pool.Ping(ctx) }

func (r *Repo) inTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return model.ErrNotFound
	}
	return err
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func nullable[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

func insertActivity(ctx context.Context, q querier, acts ...model.Activity) error {
	for _, a := range acts {
		if a.Action == "" {
			continue
		}
		data := a.Data
		if data == nil {
			data = map[string]any{}
		}
		raw, err := json.Marshal(data)
		if err != nil {
			return err
		}
		if _, err := q.Exec(ctx, `INSERT INTO activity (workspace_id, project_id, task_id, actor_id, action, data, created_at)
			VALUES ($1, $2, $3, $4, $5, $6::text::jsonb, $7)`,
			a.WorkspaceID, nullable(a.ProjectID), nullable(a.TaskID), a.ActorID, a.Action, string(raw), a.CreatedAt); err != nil {
			return err
		}
	}
	return nil
}

// ---- usuarios ----

const userCols = `id, google_sub, email, name, avatar_url, created_at, last_login_at`

func scanUser(row pgx.Row) (model.User, error) {
	var u model.User
	err := row.Scan(&u.ID, &u.GoogleSub, &u.Email, &u.Name, &u.AvatarURL, &u.CreatedAt, &u.LastLoginAt)
	return u, notFound(err)
}

func (r *Repo) UpsertGoogleUser(ctx context.Context, u model.User) (model.User, error) {
	return scanUser(r.pool.QueryRow(ctx, `INSERT INTO users (id, google_sub, email, name, avatar_url, created_at, last_login_at)
		VALUES ($1, $2, $3, $4, $5, $6, $6)
		ON CONFLICT (google_sub) DO UPDATE SET email = EXCLUDED.email, name = EXCLUDED.name,
			avatar_url = EXCLUDED.avatar_url, last_login_at = EXCLUDED.last_login_at
		RETURNING `+userCols, u.ID, u.GoogleSub, u.Email, u.Name, u.AvatarURL, u.CreatedAt))
}

func (r *Repo) GetUser(ctx context.Context, id string) (model.User, error) {
	return scanUser(r.pool.QueryRow(ctx, `SELECT `+userCols+` FROM users WHERE id = $1`, id))
}

// ---- sesiones ----

func (r *Repo) CreateSession(ctx context.Context, s model.Session) error {
	_, err := r.pool.Exec(ctx, `INSERT INTO sessions (id, user_id, refresh_hash, created_at, refreshed_at, expires_at, max_expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, s.ID, s.UserID, s.RefreshHash, s.CreatedAt, s.RefreshedAt, s.ExpiresAt, s.MaxExpiresAt)
	return err
}

func (r *Repo) GetSession(ctx context.Context, id string) (model.Session, error) {
	var s model.Session
	err := r.pool.QueryRow(ctx, `SELECT id, user_id, refresh_hash, previous_refresh_hash, created_at, refreshed_at,
		expires_at, max_expires_at, revoked_at FROM sessions WHERE id = $1`, id).
		Scan(&s.ID, &s.UserID, &s.RefreshHash, &s.PreviousRefreshHash, &s.CreatedAt, &s.RefreshedAt,
			&s.ExpiresAt, &s.MaxExpiresAt, &s.RevokedAt)
	return s, notFound(err)
}

func (r *Repo) RotateSession(ctx context.Context, id string, currentHash, newHash []byte, refreshedAt, expiresAt time.Time) error {
	tag, err := r.pool.Exec(ctx, `UPDATE sessions SET previous_refresh_hash = refresh_hash, refresh_hash = $3,
		refreshed_at = $4, expires_at = $5
		WHERE id = $1 AND refresh_hash = $2 AND revoked_at IS NULL`, id, currentHash, newHash, refreshedAt, expiresAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return model.ErrNotFound
	}
	return nil
}

func (r *Repo) RevokeSession(ctx context.Context, id string, at time.Time) error {
	_, err := r.pool.Exec(ctx, `UPDATE sessions SET revoked_at = $2 WHERE id = $1 AND revoked_at IS NULL`, id, at)
	return err
}

// ---- workspaces ----

func (r *Repo) CreateWorkspace(ctx context.Context, w model.Workspace, owner model.Member) error {
	return r.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO workspaces (id, name, created_by, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5)`, w.ID, w.Name, w.CreatedBy, w.CreatedAt, w.UpdatedAt); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role, joined_at)
			VALUES ($1, $2, $3, $4)`, owner.WorkspaceID, owner.UserID, string(owner.Role), owner.JoinedAt)
		return err
	})
}

func (r *Repo) ListUserWorkspaces(ctx context.Context, userID string) ([]model.WorkspaceWithRole, error) {
	rows, err := r.pool.Query(ctx, `SELECT w.id, w.name, m.role, w.created_at
		FROM workspaces w JOIN workspace_members m ON m.workspace_id = w.id
		WHERE m.user_id = $1 ORDER BY w.name, w.id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.WorkspaceWithRole{}
	for rows.Next() {
		var w model.WorkspaceWithRole
		var role string
		if err := rows.Scan(&w.ID, &w.Name, &role, &w.CreatedAt); err != nil {
			return nil, err
		}
		w.Role = model.Role(role)
		out = append(out, w)
	}
	return out, rows.Err()
}

func (r *Repo) GetWorkspace(ctx context.Context, id string) (model.Workspace, error) {
	var w model.Workspace
	err := r.pool.QueryRow(ctx, `SELECT id, name, created_by, created_at, updated_at FROM workspaces WHERE id = $1`, id).
		Scan(&w.ID, &w.Name, &w.CreatedBy, &w.CreatedAt, &w.UpdatedAt)
	return w, notFound(err)
}

func (r *Repo) UpdateWorkspace(ctx context.Context, w model.Workspace) error {
	tag, err := r.pool.Exec(ctx, `UPDATE workspaces SET name = $2, updated_at = $3 WHERE id = $1`, w.ID, w.Name, w.UpdatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return model.ErrNotFound
	}
	return nil
}

func (r *Repo) DeleteWorkspace(ctx context.Context, id string) error {
	tag, err := r.pool.Exec(ctx, `DELETE FROM workspaces WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return model.ErrNotFound
	}
	return nil
}

func (r *Repo) GetMember(ctx context.Context, workspaceID, userID string) (model.Member, error) {
	m := model.Member{WorkspaceID: workspaceID, UserID: userID}
	var role string
	err := r.pool.QueryRow(ctx, `SELECT role, joined_at FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`,
		workspaceID, userID).Scan(&role, &m.JoinedAt)
	m.Role = model.Role(role)
	return m, notFound(err)
}

func (r *Repo) ListMembers(ctx context.Context, workspaceID string) ([]model.MemberWithUser, error) {
	rows, err := r.pool.Query(ctx, `SELECT u.id, u.name, u.email, u.avatar_url, m.role, m.joined_at
		FROM workspace_members m JOIN users u ON u.id = m.user_id
		WHERE m.workspace_id = $1 ORDER BY u.name, u.id`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.MemberWithUser{}
	for rows.Next() {
		var m model.MemberWithUser
		var role string
		if err := rows.Scan(&m.User.ID, &m.User.Name, &m.User.Email, &m.User.AvatarURL, &role, &m.JoinedAt); err != nil {
			return nil, err
		}
		m.Role = model.Role(role)
		out = append(out, m)
	}
	return out, rows.Err()
}

func (r *Repo) CountMembers(ctx context.Context, workspaceID string) (int, error) {
	var n int
	err := r.pool.QueryRow(ctx, `SELECT count(*) FROM workspace_members WHERE workspace_id = $1`, workspaceID).Scan(&n)
	return n, err
}

func (r *Repo) IsMemberEmail(ctx context.Context, workspaceID, email string) (bool, error) {
	var ok bool
	err := r.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspace_members m JOIN users u ON u.id = m.user_id
		WHERE m.workspace_id = $1 AND lower(u.email) = lower($2))`, workspaceID, email).Scan(&ok)
	return ok, err
}

// lockMembership bloquea el workspace (serializa cambios de membresía) y devuelve el rol del usuario
// y el número de owners, con las filas de owners bloqueadas FOR UPDATE.
func lockMembership(ctx context.Context, tx pgx.Tx, workspaceID, userID string) (model.Role, int, error) {
	var id string
	if err := tx.QueryRow(ctx, `SELECT id FROM workspaces WHERE id = $1 FOR UPDATE`, workspaceID).Scan(&id); err != nil {
		return "", 0, notFound(err)
	}
	var role string
	if err := tx.QueryRow(ctx, `SELECT role FROM workspace_members WHERE workspace_id = $1 AND user_id = $2 FOR UPDATE`,
		workspaceID, userID).Scan(&role); err != nil {
		return "", 0, notFound(err)
	}
	rows, err := tx.Query(ctx, `SELECT user_id FROM workspace_members WHERE workspace_id = $1 AND role = 'owner' FOR UPDATE`, workspaceID)
	if err != nil {
		return "", 0, err
	}
	defer rows.Close()
	owners := 0
	for rows.Next() {
		owners++
	}
	return model.Role(role), owners, rows.Err()
}

func (r *Repo) ChangeMemberRole(ctx context.Context, workspaceID, userID string, role model.Role, act model.Activity) error {
	return r.inTx(ctx, func(tx pgx.Tx) error {
		cur, owners, err := lockMembership(ctx, tx, workspaceID, userID)
		if err != nil {
			return err
		}
		if cur == model.RoleOwner && role != model.RoleOwner && owners <= 1 {
			return model.ErrLastOwner
		}
		if _, err := tx.Exec(ctx, `UPDATE workspace_members SET role = $3 WHERE workspace_id = $1 AND user_id = $2`,
			workspaceID, userID, string(role)); err != nil {
			return err
		}
		return insertActivity(ctx, tx, act)
	})
}

func (r *Repo) RemoveMember(ctx context.Context, workspaceID, userID string, act model.Activity) error {
	return r.inTx(ctx, func(tx pgx.Tx) error {
		cur, owners, err := lockMembership(ctx, tx, workspaceID, userID)
		if err != nil {
			return err
		}
		if cur == model.RoleOwner && owners <= 1 {
			return model.ErrLastOwner
		}
		if _, err := tx.Exec(ctx, `DELETE FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`, workspaceID, userID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM task_assignees ta USING tasks t, projects p
			WHERE ta.task_id = t.id AND t.project_id = p.id AND p.workspace_id = $1 AND ta.user_id = $2`, workspaceID, userID); err != nil {
			return err
		}
		return insertActivity(ctx, tx, act)
	})
}

// ---- invitaciones ----

const invitationCols = `id, workspace_id, email, role, token_hash, invited_by, created_at, expires_at, accepted_at, accepted_by, revoked_at`

func scanInvitation(row pgx.Row) (model.Invitation, error) {
	var i model.Invitation
	var role string
	err := row.Scan(&i.ID, &i.WorkspaceID, &i.Email, &role, &i.TokenHash, &i.InvitedBy, &i.CreatedAt, &i.ExpiresAt,
		&i.AcceptedAt, &i.AcceptedBy, &i.RevokedAt)
	i.Role = model.Role(role)
	return i, err
}

func (r *Repo) CreateInvitation(ctx context.Context, inv model.Invitation, now time.Time) error {
	return r.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE invitations SET revoked_at = $3
			WHERE workspace_id = $1 AND lower(email) = lower($2) AND accepted_at IS NULL AND revoked_at IS NULL`,
			inv.WorkspaceID, inv.Email, now); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO invitations (id, workspace_id, email, role, token_hash, invited_by, created_at, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			inv.ID, inv.WorkspaceID, inv.Email, string(inv.Role), inv.TokenHash, inv.InvitedBy, inv.CreatedAt, inv.ExpiresAt)
		return err
	})
}

func (r *Repo) ListPendingInvitations(ctx context.Context, workspaceID string, now time.Time) ([]model.Invitation, error) {
	rows, err := r.pool.Query(ctx, `SELECT `+invitationCols+` FROM invitations
		WHERE workspace_id = $1 AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at > $2
		ORDER BY created_at DESC`, workspaceID, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Invitation{}
	for rows.Next() {
		inv, err := scanInvitation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, inv)
	}
	return out, rows.Err()
}

func (r *Repo) GetInvitation(ctx context.Context, id string) (model.Invitation, error) {
	inv, err := scanInvitation(r.pool.QueryRow(ctx, `SELECT `+invitationCols+` FROM invitations WHERE id = $1`, id))
	return inv, notFound(err)
}

func (r *Repo) GetInvitationByTokenHash(ctx context.Context, hash []byte) (model.Invitation, error) {
	inv, err := scanInvitation(r.pool.QueryRow(ctx, `SELECT `+invitationCols+` FROM invitations WHERE token_hash = $1`, hash))
	return inv, notFound(err)
}

func (r *Repo) RevokeInvitation(ctx context.Context, id string, at time.Time) error {
	_, err := r.pool.Exec(ctx, `UPDATE invitations SET revoked_at = $2
		WHERE id = $1 AND accepted_at IS NULL AND revoked_at IS NULL`, id, at)
	return err
}

func (r *Repo) AcceptInvitation(ctx context.Context, invitationID, userID string, now time.Time) (model.Member, error) {
	var m model.Member
	err := r.inTx(ctx, func(tx pgx.Tx) error {
		var wid, role string
		err := tx.QueryRow(ctx, `UPDATE invitations SET accepted_at = $2, accepted_by = $3
			WHERE id = $1 AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at > $2
			RETURNING workspace_id, role`, invitationID, now, userID).Scan(&wid, &role)
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ErrInvitationNotFound
		}
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role, joined_at)
			VALUES ($1, $2, $3, $4) ON CONFLICT (workspace_id, user_id) DO NOTHING`, wid, userID, role, now)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 1 {
			if err := insertActivity(ctx, tx, model.Activity{WorkspaceID: wid, ActorID: userID, Action: "member.joined",
				Data: map[string]any{"user_id": userID, "role": role}, CreatedAt: now}); err != nil {
				return err
			}
		}
		var cur string
		m = model.Member{WorkspaceID: wid, UserID: userID}
		if err := tx.QueryRow(ctx, `SELECT role, joined_at FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`,
			wid, userID).Scan(&cur, &m.JoinedAt); err != nil {
			return err
		}
		m.Role = model.Role(cur)
		return nil
	})
	return m, err
}

// ---- proyectos ----

const projectCols = `p.id, p.workspace_id, p.key, p.name, p.description, p.color, p.next_task_number, p.archived_at,
	p.created_by, p.created_at, p.updated_at`

func scanProject(row pgx.Row, extra ...any) (model.Project, error) {
	var p model.Project
	dest := append([]any{&p.ID, &p.WorkspaceID, &p.Key, &p.Name, &p.Description, &p.Color, &p.NextTaskNumber,
		&p.ArchivedAt, &p.CreatedBy, &p.CreatedAt, &p.UpdatedAt}, extra...)
	err := row.Scan(dest...)
	p.Archived = p.ArchivedAt != nil
	return p, err
}

func (r *Repo) CreateProject(ctx context.Context, p model.Project, cols []model.Column, act model.Activity) error {
	return r.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, workspace_id, key, name, description, color, created_by, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
			p.ID, p.WorkspaceID, p.Key, p.Name, p.Description, p.Color, p.CreatedBy, p.CreatedAt, p.UpdatedAt); err != nil {
			if isUniqueViolation(err) {
				return model.ErrDuplicateKey
			}
			return err
		}
		for _, c := range cols {
			if _, err := tx.Exec(ctx, `INSERT INTO board_columns (id, project_id, name, position, is_done, created_at)
				VALUES ($1, $2, $3, $4, $5, $6)`, c.ID, c.ProjectID, c.Name, c.Position, c.IsDone, c.CreatedAt); err != nil {
				return err
			}
		}
		return insertActivity(ctx, tx, act)
	})
}

func (r *Repo) GetProject(ctx context.Context, id string) (model.Project, error) {
	p, err := scanProject(r.pool.QueryRow(ctx, `SELECT `+projectCols+` FROM projects p WHERE p.id = $1`, id))
	return p, notFound(err)
}

func (r *Repo) ListProjects(ctx context.Context, workspaceID string, includeArchived bool) ([]model.ProjectSummary, error) {
	rows, err := r.pool.Query(ctx, `SELECT `+projectCols+`,
			(SELECT count(*) FROM tasks t WHERE t.project_id = p.id AND t.archived_at IS NULL),
			(SELECT count(*) FROM tasks t WHERE t.project_id = p.id AND t.archived_at IS NULL AND t.completed_at IS NULL)
		FROM projects p
		WHERE p.workspace_id = $1 AND ($2::boolean OR p.archived_at IS NULL)
		ORDER BY p.name, p.id`, workspaceID, includeArchived)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.ProjectSummary{}
	for rows.Next() {
		var s model.ProjectSummary
		p, err := scanProject(rows, &s.TaskCount, &s.OpenTaskCount)
		if err != nil {
			return nil, err
		}
		s.Project = p
		out = append(out, s)
	}
	return out, rows.Err()
}

func (r *Repo) UpdateProject(ctx context.Context, p model.Project) error {
	tag, err := r.pool.Exec(ctx, `UPDATE projects SET name = $2, description = $3, color = $4, archived_at = $5, updated_at = $6
		WHERE id = $1`, p.ID, p.Name, p.Description, p.Color, p.ArchivedAt, p.UpdatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return model.ErrNotFound
	}
	return nil
}

func (r *Repo) DeleteProject(ctx context.Context, id string) error {
	tag, err := r.pool.Exec(ctx, `DELETE FROM projects WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return model.ErrNotFound
	}
	return nil
}

func lockProject(ctx context.Context, tx pgx.Tx, projectID string) error {
	var id string
	return notFound(tx.QueryRow(ctx, `SELECT id FROM projects WHERE id = $1 FOR NO KEY UPDATE`, projectID).Scan(&id))
}

// ---- columnas ----

const columnCols = `id, project_id, name, position, is_done, created_at`

func scanColumn(row pgx.Row) (model.Column, error) {
	var c model.Column
	err := row.Scan(&c.ID, &c.ProjectID, &c.Name, &c.Position, &c.IsDone, &c.CreatedAt)
	return c, err
}

func (r *Repo) ListColumns(ctx context.Context, projectID string) ([]model.Column, error) {
	rows, err := r.pool.Query(ctx, `SELECT `+columnCols+` FROM board_columns WHERE project_id = $1 ORDER BY position, id`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Column{}
	for rows.Next() {
		c, err := scanColumn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (r *Repo) GetColumn(ctx context.Context, id string) (model.Column, error) {
	c, err := scanColumn(r.pool.QueryRow(ctx, `SELECT `+columnCols+` FROM board_columns WHERE id = $1`, id))
	return c, notFound(err)
}

func (r *Repo) CreateColumn(ctx context.Context, c model.Column, max int) (model.Column, error) {
	err := r.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockProject(ctx, tx, c.ProjectID); err != nil {
			return err
		}
		var n int
		var maxPos float64
		if err := tx.QueryRow(ctx, `SELECT count(*), COALESCE(max(position), 0) FROM board_columns WHERE project_id = $1`,
			c.ProjectID).Scan(&n, &maxPos); err != nil {
			return err
		}
		if n >= max {
			return model.ErrLimitReached
		}
		c.Position = maxPos + repository.PositionStep
		_, err := tx.Exec(ctx, `INSERT INTO board_columns (id, project_id, name, position, is_done, created_at)
			VALUES ($1, $2, $3, $4, $5, $6)`, c.ID, c.ProjectID, c.Name, c.Position, c.IsDone, c.CreatedAt)
		return err
	})
	return c, err
}

// placeInList calcula la posición de un elemento tras afterID en la lista ordenada de "hermanos"
// (excluido el propio elemento). listSQL devuelve id, position ordenados; renumberSQL renumera en pasos de 1000.
func placeInList(ctx context.Context, tx pgx.Tx, listSQL, renumberSQL string, args []any, afterID *string) (float64, error) {
	for attempt := 0; attempt < 2; attempt++ {
		rows, err := tx.Query(ctx, listSQL, args...)
		if err != nil {
			return 0, err
		}
		var ids []string
		var pos []float64
		for rows.Next() {
			var id string
			var p float64
			if err := rows.Scan(&id, &p); err != nil {
				rows.Close()
				return 0, err
			}
			ids = append(ids, id)
			pos = append(pos, p)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, err
		}
		var prev, next *float64
		if afterID == nil {
			if len(pos) > 0 {
				next = &pos[0]
			}
		} else {
			idx := -1
			for i, id := range ids {
				if id == *afterID {
					idx = i
					break
				}
			}
			if idx < 0 {
				return 0, model.ErrInvalidReference
			}
			prev = &pos[idx]
			if idx+1 < len(pos) {
				next = &pos[idx+1]
			}
		}
		p, renumber := repository.PositionAfter(prev, next)
		if !renumber {
			return p, nil
		}
		if _, err := tx.Exec(ctx, renumberSQL, args...); err != nil {
			return 0, err
		}
	}
	return 0, errors.New("no se pudo calcular la posición")
}

func (r *Repo) UpdateColumn(ctx context.Context, c model.Column, reorder bool, afterID *string, now time.Time) (model.Column, error) {
	var out model.Column
	err := r.inTx(ctx, func(tx pgx.Tx) error {
		cur, err := scanColumn(tx.QueryRow(ctx, `SELECT `+columnCols+` FROM board_columns WHERE id = $1`, c.ID))
		if err != nil {
			return notFound(err)
		}
		if err := lockProject(ctx, tx, cur.ProjectID); err != nil {
			return err
		}
		pos := cur.Position
		if reorder {
			pos, err = placeInList(ctx, tx,
				`SELECT id, position FROM board_columns WHERE project_id = $1 AND id <> $2 ORDER BY position, id`,
				`UPDATE board_columns b SET position = s.rn * 1000
					FROM (SELECT id, row_number() OVER (ORDER BY position, id) AS rn
					      FROM board_columns WHERE project_id = $1 AND id <> $2) s
					WHERE b.id = s.id`,
				[]any{cur.ProjectID, cur.ID}, afterID)
			if err != nil {
				return err
			}
		}
		out, err = scanColumn(tx.QueryRow(ctx, `UPDATE board_columns SET name = $2, is_done = $3, position = $4
			WHERE id = $1 RETURNING `+columnCols, c.ID, c.Name, c.IsDone, pos))
		if err != nil {
			return err
		}
		if cur.IsDone != c.IsDone {
			if _, err := tx.Exec(ctx, `UPDATE tasks SET
					completed_at = CASE WHEN $2::boolean THEN COALESCE(completed_at, $3) ELSE NULL END,
					updated_at = $3, version = version + 1
				WHERE column_id = $1`, c.ID, c.IsDone, now); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

func (r *Repo) DeleteColumn(ctx context.Context, id string) error {
	return r.inTx(ctx, func(tx pgx.Tx) error {
		var projectID string
		if err := tx.QueryRow(ctx, `SELECT project_id FROM board_columns WHERE id = $1`, id).Scan(&projectID); err != nil {
			return notFound(err)
		}
		if err := lockProject(ctx, tx, projectID); err != nil {
			return err
		}
		var cols, active int
		if err := tx.QueryRow(ctx, `SELECT
				(SELECT count(*) FROM board_columns WHERE project_id = $1),
				(SELECT count(*) FROM tasks WHERE column_id = $2 AND archived_at IS NULL)`, projectID, id).Scan(&cols, &active); err != nil {
			return err
		}
		if cols <= 1 {
			return model.ErrLastColumn
		}
		if active > 0 {
			return model.ErrColumnNotEmpty
		}
		var target string
		if err := tx.QueryRow(ctx, `SELECT id FROM board_columns WHERE project_id = $1 AND id <> $2
			ORDER BY position, id LIMIT 1`, projectID, id).Scan(&target); err != nil {
			return err
		}
		// Las tareas archivadas de la columna pasan al final de la primera columna restante.
		if _, err := tx.Exec(ctx, `UPDATE tasks t SET column_id = $2,
				position = (SELECT COALESCE(max(position), 0) FROM tasks WHERE column_id = $2) + s.rn * 1000
			FROM (SELECT id, row_number() OVER (ORDER BY position, id) AS rn FROM tasks WHERE column_id = $1) s
			WHERE t.id = s.id`, id, target); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM board_columns WHERE id = $1`, id)
		return err
	})
}

// ---- etiquetas ----

const labelCols = `id, project_id, name, color, created_at`

func scanLabel(row pgx.Row) (model.Label, error) {
	var l model.Label
	err := row.Scan(&l.ID, &l.ProjectID, &l.Name, &l.Color, &l.CreatedAt)
	return l, err
}

func (r *Repo) ListLabels(ctx context.Context, projectID string) ([]model.Label, error) {
	rows, err := r.pool.Query(ctx, `SELECT `+labelCols+` FROM labels WHERE project_id = $1 ORDER BY name, id`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Label{}
	for rows.Next() {
		l, err := scanLabel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func (r *Repo) GetLabel(ctx context.Context, id string) (model.Label, error) {
	l, err := scanLabel(r.pool.QueryRow(ctx, `SELECT `+labelCols+` FROM labels WHERE id = $1`, id))
	return l, notFound(err)
}

func (r *Repo) CreateLabel(ctx context.Context, l model.Label, max int) error {
	return r.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockProject(ctx, tx, l.ProjectID); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM labels WHERE project_id = $1`, l.ProjectID).Scan(&n); err != nil {
			return err
		}
		if n >= max {
			return model.ErrLimitReached
		}
		_, err := tx.Exec(ctx, `INSERT INTO labels (id, project_id, name, color, created_at) VALUES ($1, $2, $3, $4, $5)`,
			l.ID, l.ProjectID, l.Name, l.Color, l.CreatedAt)
		if isUniqueViolation(err) {
			return model.ErrDuplicateLabel
		}
		return err
	})
}

func (r *Repo) UpdateLabel(ctx context.Context, l model.Label) error {
	tag, err := r.pool.Exec(ctx, `UPDATE labels SET name = $2, color = $3 WHERE id = $1`, l.ID, l.Name, l.Color)
	if isUniqueViolation(err) {
		return model.ErrDuplicateLabel
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return model.ErrNotFound
	}
	return nil
}

func (r *Repo) DeleteLabel(ctx context.Context, id string, now time.Time) error {
	return r.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE tasks SET version = version + 1, updated_at = $2
			WHERE id IN (SELECT task_id FROM task_labels WHERE label_id = $1)`, id, now); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM labels WHERE id = $1`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return model.ErrNotFound
		}
		return nil
	})
}

// ---- tareas ----

const taskSelect = `SELECT t.id, t.project_id, p.workspace_id, p.key, t.number, t.column_id, t.title, t.description, t.priority,
	to_char(t.start_date, 'YYYY-MM-DD'), to_char(t.due_date, 'YYYY-MM-DD'), t.estimate_hours::float8,
	t.position, t.completed_at, t.archived_at, t.created_by, t.created_at, t.updated_at, t.version`

func scanTask(row pgx.Row, extra ...any) (model.Task, error) {
	var t model.Task
	var key, priority string
	dest := append([]any{&t.ID, &t.ProjectID, &t.WorkspaceID, &key, &t.Number, &t.ColumnID, &t.Title, &t.Description, &priority,
		&t.StartDate, &t.DueDate, &t.EstimateHours, &t.Position, &t.CompletedAt, &t.ArchivedAt, &t.CreatedBy,
		&t.CreatedAt, &t.UpdatedAt, &t.Version}, extra...)
	if err := row.Scan(dest...); err != nil {
		return t, err
	}
	t.Key = key + "-" + strconv.Itoa(t.Number)
	t.Priority = model.Priority(priority)
	t.Archived = t.ArchivedAt != nil
	t.Assignees = []model.UserRef{}
	t.Labels = []model.LabelRef{}
	return t, nil
}

// loadRelations completa responsables y etiquetas de las tareas en dos consultas.
func loadRelations(ctx context.Context, q querier, tasks []*model.Task) error {
	if len(tasks) == 0 {
		return nil
	}
	ids := make([]string, len(tasks))
	byID := make(map[string]*model.Task, len(tasks))
	for i, t := range tasks {
		ids[i] = t.ID
		byID[t.ID] = t
	}
	rows, err := q.Query(ctx, `SELECT ta.task_id, u.id, u.name, u.avatar_url
		FROM task_assignees ta JOIN users u ON u.id = ta.user_id
		WHERE ta.task_id = ANY ($1::text[]::uuid[]) ORDER BY u.name, u.id`, ids)
	if err != nil {
		return err
	}
	for rows.Next() {
		var tid string
		var u model.UserRef
		if err := rows.Scan(&tid, &u.ID, &u.Name, &u.AvatarURL); err != nil {
			rows.Close()
			return err
		}
		if t := byID[tid]; t != nil {
			t.Assignees = append(t.Assignees, u)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = q.Query(ctx, `SELECT tl.task_id, l.id, l.name, l.color
		FROM task_labels tl JOIN labels l ON l.id = tl.label_id
		WHERE tl.task_id = ANY ($1::text[]::uuid[]) ORDER BY l.name, l.id`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var tid string
		var l model.LabelRef
		if err := rows.Scan(&tid, &l.ID, &l.Name, &l.Color); err != nil {
			return err
		}
		if t := byID[tid]; t != nil {
			t.Labels = append(t.Labels, l)
		}
	}
	return rows.Err()
}

func getTask(ctx context.Context, q querier, id string) (model.Task, error) {
	t, err := scanTask(q.QueryRow(ctx, taskSelect+` FROM tasks t JOIN projects p ON p.id = t.project_id WHERE t.id = $1`, id))
	if err != nil {
		return t, notFound(err)
	}
	if err := loadRelations(ctx, q, []*model.Task{&t}); err != nil {
		return t, err
	}
	return t, nil
}

func setAssignees(ctx context.Context, tx pgx.Tx, taskID string, ids []string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM task_assignees WHERE task_id = $1`, taskID); err != nil {
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO task_assignees (task_id, user_id)
		SELECT $1, u FROM unnest($2::text[]::uuid[]) AS u ON CONFLICT DO NOTHING`, taskID, ids)
	return err
}

func setLabels(ctx context.Context, tx pgx.Tx, taskID string, ids []string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM task_labels WHERE task_id = $1`, taskID); err != nil {
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO task_labels (task_id, label_id)
		SELECT $1, l FROM unnest($2::text[]::uuid[]) AS l ON CONFLICT DO NOTHING`, taskID, ids)
	return err
}

func endOfColumn(ctx context.Context, tx pgx.Tx, columnID string) (float64, error) {
	var maxPos *float64
	if err := tx.QueryRow(ctx, `SELECT max(position) FROM tasks WHERE column_id = $1`, columnID).Scan(&maxPos); err != nil {
		return 0, err
	}
	p, _ := repository.PositionAfter(maxPos, nil)
	return p, nil
}

func (r *Repo) CreateTask(ctx context.Context, t model.Task, assigneeIDs, labelIDs []string, act model.Activity) (model.Task, error) {
	var out model.Task
	err := r.inTx(ctx, func(tx pgx.Tx) error {
		// Incremento atómico: la fila del proyecto queda bloqueada hasta el commit.
		if err := tx.QueryRow(ctx, `UPDATE projects SET next_task_number = next_task_number + 1
			WHERE id = $1 RETURNING next_task_number - 1`, t.ProjectID).Scan(&t.Number); err != nil {
			return notFound(err)
		}
		pos, err := endOfColumn(ctx, tx, t.ColumnID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tasks (id, project_id, column_id, number, title, description, priority,
				start_date, due_date, estimate_hours, position, completed_at, created_by, created_at, updated_at, version)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8::text::date, $9::text::date, $10::float8, $11, $12, $13, $14, $15, 1)`,
			t.ID, t.ProjectID, t.ColumnID, t.Number, t.Title, t.Description, string(t.Priority),
			nullable(t.StartDate), nullable(t.DueDate), nullable(t.EstimateHours), pos, t.CompletedAt,
			t.CreatedBy, t.CreatedAt, t.UpdatedAt); err != nil {
			return err
		}
		if err := setAssignees(ctx, tx, t.ID, assigneeIDs); err != nil {
			return err
		}
		if err := setLabels(ctx, tx, t.ID, labelIDs); err != nil {
			return err
		}
		if err := insertActivity(ctx, tx, act); err != nil {
			return err
		}
		out, err = getTask(ctx, tx, t.ID)
		return err
	})
	return out, err
}

func (r *Repo) GetTask(ctx context.Context, id string) (model.Task, error) {
	return getTask(ctx, r.pool, id)
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

func (r *Repo) ListTasks(ctx context.Context, projectID string, f model.TaskFilter) ([]model.Task, error) {
	var sb strings.Builder
	args := []any{projectID}
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	sb.WriteString(taskSelect)
	sb.WriteString(` FROM tasks t JOIN projects p ON p.id = t.project_id JOIN board_columns c ON c.id = t.column_id
		WHERE t.project_id = $1`)
	if f.Archived {
		sb.WriteString(` AND t.archived_at IS NOT NULL`)
	} else {
		sb.WriteString(` AND t.archived_at IS NULL`)
	}
	if f.ColumnID != "" {
		sb.WriteString(` AND t.column_id = ` + arg(f.ColumnID))
	}
	if len(f.AssigneeIDs) > 0 || f.AssigneeNone {
		var parts []string
		if len(f.AssigneeIDs) > 0 {
			parts = append(parts, `EXISTS (SELECT 1 FROM task_assignees a WHERE a.task_id = t.id AND a.user_id = ANY (`+
				arg(f.AssigneeIDs)+`::text[]::uuid[]))`)
		}
		if f.AssigneeNone {
			parts = append(parts, `NOT EXISTS (SELECT 1 FROM task_assignees a WHERE a.task_id = t.id)`)
		}
		sb.WriteString(` AND (` + strings.Join(parts, ` OR `) + `)`)
	}
	if len(f.LabelIDs) > 0 {
		sb.WriteString(` AND EXISTS (SELECT 1 FROM task_labels l WHERE l.task_id = t.id AND l.label_id = ANY (` +
			arg(f.LabelIDs) + `::text[]::uuid[]))`)
	}
	if len(f.Priorities) > 0 {
		ps := make([]string, len(f.Priorities))
		for i, p := range f.Priorities {
			ps[i] = string(p)
		}
		sb.WriteString(` AND t.priority = ANY (` + arg(ps) + `::text[])`)
	}
	switch f.Due {
	case model.DueOverdue:
		sb.WriteString(` AND t.due_date < ` + arg(f.Today) + `::text::date AND t.completed_at IS NULL`)
	case model.DueToday:
		sb.WriteString(` AND t.due_date = ` + arg(f.Today) + `::text::date`)
	case model.DueWeek:
		sb.WriteString(` AND t.due_date BETWEEN ` + arg(f.Today) + `::text::date AND ` + arg(f.WeekEnd) + `::text::date`)
	case model.DueNone:
		sb.WriteString(` AND t.due_date IS NULL`)
	}
	if f.Q != "" {
		sb.WriteString(` AND t.title ILIKE ` + arg("%"+escapeLike(f.Q)+"%"))
	}
	sb.WriteString(` ORDER BY c.position, t.column_id, t.position, t.number`)
	if f.Limit > 0 {
		sb.WriteString(` LIMIT ` + arg(f.Limit))
	}

	rows, err := r.pool.Query(ctx, sb.String(), args...)
	if err != nil {
		return nil, err
	}
	out := []model.Task{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	ptrs := make([]*model.Task, len(out))
	for i := range out {
		ptrs[i] = &out[i]
	}
	return out, loadRelations(ctx, r.pool, ptrs)
}

func (r *Repo) UpdateTask(ctx context.Context, t model.Task, expectedVersion int, assigneeIDs, labelIDs *[]string, acts []model.Activity) (model.Task, error) {
	var out model.Task
	err := r.inTx(ctx, func(tx pgx.Tx) error {
		var curColumn string
		var curVersion int
		var pos float64
		if err := tx.QueryRow(ctx, `SELECT column_id, version, position FROM tasks WHERE id = $1 FOR UPDATE`, t.ID).
			Scan(&curColumn, &curVersion, &pos); err != nil {
			return notFound(err)
		}
		if curVersion != expectedVersion {
			return model.ErrVersionConflict
		}
		if curColumn != t.ColumnID {
			var err error
			if pos, err = endOfColumn(ctx, tx, t.ColumnID); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE tasks SET column_id = $2, title = $3, description = $4, priority = $5,
				start_date = $6::text::date, due_date = $7::text::date, estimate_hours = $8::float8, position = $9,
				completed_at = $10, archived_at = $11, updated_at = $12, version = version + 1
			WHERE id = $1 AND version = $13`,
			t.ID, t.ColumnID, t.Title, t.Description, string(t.Priority), nullable(t.StartDate), nullable(t.DueDate),
			nullable(t.EstimateHours), pos, t.CompletedAt, t.ArchivedAt, t.UpdatedAt, expectedVersion)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return model.ErrVersionConflict
		}
		if assigneeIDs != nil {
			if err := setAssignees(ctx, tx, t.ID, *assigneeIDs); err != nil {
				return err
			}
		}
		if labelIDs != nil {
			if err := setLabels(ctx, tx, t.ID, *labelIDs); err != nil {
				return err
			}
		}
		if err := insertActivity(ctx, tx, acts...); err != nil {
			return err
		}
		out, err = getTask(ctx, tx, t.ID)
		return err
	})
	return out, err
}

func (r *Repo) MoveTask(ctx context.Context, taskID, columnID string, afterID *string, done bool, now time.Time, act model.Activity) (model.Task, error) {
	var out model.Task
	err := r.inTx(ctx, func(tx pgx.Tx) error {
		var id string
		if err := tx.QueryRow(ctx, `SELECT id FROM tasks WHERE id = $1 FOR UPDATE`, taskID).Scan(&id); err != nil {
			return notFound(err)
		}
		// Bloquear la columna destino serializa los movimientos concurrentes hacia ella.
		if err := tx.QueryRow(ctx, `SELECT id FROM board_columns WHERE id = $1 FOR NO KEY UPDATE`, columnID).Scan(&id); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return model.ErrInvalidReference
			}
			return err
		}
		pos, err := placeInList(ctx, tx,
			`SELECT id, position FROM tasks WHERE column_id = $1 AND id <> $2 ORDER BY position, id`,
			`UPDATE tasks t SET position = s.rn * 1000
				FROM (SELECT id, row_number() OVER (ORDER BY position, id) AS rn
				      FROM tasks WHERE column_id = $1 AND id <> $2) s
				WHERE t.id = s.id`,
			[]any{columnID, taskID}, afterID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE tasks SET column_id = $2, position = $3,
				completed_at = CASE WHEN $4::boolean THEN COALESCE(completed_at, $5) ELSE NULL END,
				updated_at = $5, version = version + 1
			WHERE id = $1`, taskID, columnID, pos, done, now); err != nil {
			return err
		}
		if err := insertActivity(ctx, tx, act); err != nil {
			return err
		}
		out, err = getTask(ctx, tx, taskID)
		return err
	})
	return out, err
}

func (r *Repo) DeleteTask(ctx context.Context, id string, act model.Activity) error {
	return r.inTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM tasks WHERE id = $1`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return model.ErrNotFound
		}
		return insertActivity(ctx, tx, act)
	})
}

func (r *Repo) ListMyTasks(ctx context.Context, workspaceID, userID string, includeDone bool, limit int) ([]model.MyTask, error) {
	rows, err := r.pool.Query(ctx, taskSelect+`, p.name, p.color, c.name
		FROM tasks t JOIN projects p ON p.id = t.project_id JOIN board_columns c ON c.id = t.column_id
		WHERE p.workspace_id = $1 AND p.archived_at IS NULL AND t.archived_at IS NULL
		  AND EXISTS (SELECT 1 FROM task_assignees a WHERE a.task_id = t.id AND a.user_id = $2)
		  AND ($3::boolean OR t.completed_at IS NULL)
		ORDER BY t.due_date ASC NULLS LAST, p.key, t.number
		LIMIT $4`, workspaceID, userID, includeDone, limit)
	if err != nil {
		return nil, err
	}
	out := []model.MyTask{}
	for rows.Next() {
		var m model.MyTask
		t, err := scanTask(rows, &m.Project.Name, &m.Project.Color, &m.ColumnName)
		if err != nil {
			rows.Close()
			return nil, err
		}
		m.Task = t
		m.Project.ID = t.ProjectID
		m.Project.Key = strings.TrimSuffix(t.Key, "-"+strconv.Itoa(t.Number))
		out = append(out, m)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	ptrs := make([]*model.Task, len(out))
	for i := range out {
		ptrs[i] = &out[i].Task
	}
	return out, loadRelations(ctx, r.pool, ptrs)
}
