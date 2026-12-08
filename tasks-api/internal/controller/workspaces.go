package controller

import (
	"context"
	"errors"
	"time"

	"github.com/speedygo-app2/tasks-api/internal/auth"
	"github.com/speedygo-app2/tasks-api/internal/model"
)

// WorkspaceInput es el cuerpo de creación/edición de un workspace.
type WorkspaceInput struct {
	Name string `json:"name"`
}

// ListWorkspaces devuelve los workspaces del usuario.
func (s *Service) ListWorkspaces(ctx context.Context, p Principal) ([]model.WorkspaceWithRole, error) {
	ws, err := s.repo.ListUserWorkspaces(ctx, p.UserID)
	if err != nil {
		return nil, s.internal(ctx, "list workspaces", err)
	}
	return ws, nil
}

// CreateWorkspace crea un workspace; el creador queda como owner.
func (s *Service) CreateWorkspace(ctx context.Context, p Principal, in WorkspaceInput) (model.WorkspaceDetail, error) {
	name, err := text("name", in.Name, 1, 80)
	if err != nil {
		return model.WorkspaceDetail{}, err
	}
	now := s.now()
	w := model.Workspace{ID: model.NewID(), Name: name, CreatedBy: p.UserID, CreatedAt: now, UpdatedAt: now}
	owner := model.Member{WorkspaceID: w.ID, UserID: p.UserID, Role: model.RoleOwner, JoinedAt: now}
	if err := s.repo.CreateWorkspace(ctx, w, owner); err != nil {
		return model.WorkspaceDetail{}, s.internal(ctx, "create workspace", err)
	}
	return model.WorkspaceDetail{
		WorkspaceWithRole: model.WorkspaceWithRole{ID: w.ID, Name: w.Name, Role: model.RoleOwner, CreatedAt: w.CreatedAt},
		MemberCount:       1,
	}, nil
}

// GetWorkspace devuelve el workspace con el rol del usuario y el número de miembros.
func (s *Service) GetWorkspace(ctx context.Context, p Principal, workspaceID string) (model.WorkspaceDetail, error) {
	role, err := s.workspaceAccess(ctx, p.UserID, workspaceID, "")
	if err != nil {
		return model.WorkspaceDetail{}, err
	}
	return s.workspaceDetail(ctx, workspaceID, role)
}

func (s *Service) workspaceDetail(ctx context.Context, workspaceID string, role model.Role) (model.WorkspaceDetail, error) {
	w, err := s.repo.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return model.WorkspaceDetail{}, s.notFoundOrInternal(ctx, "get workspace", err)
	}
	n, err := s.repo.CountMembers(ctx, workspaceID)
	if err != nil {
		return model.WorkspaceDetail{}, s.internal(ctx, "count members", err)
	}
	return model.WorkspaceDetail{
		WorkspaceWithRole: model.WorkspaceWithRole{ID: w.ID, Name: w.Name, Role: role, CreatedAt: w.CreatedAt},
		MemberCount:       n,
	}, nil
}

// RenameWorkspace cambia el nombre (admin+).
func (s *Service) RenameWorkspace(ctx context.Context, p Principal, workspaceID string, in WorkspaceInput) (model.WorkspaceDetail, error) {
	role, err := s.workspaceAccess(ctx, p.UserID, workspaceID, model.RoleAdmin)
	if err != nil {
		return model.WorkspaceDetail{}, err
	}
	name, err := text("name", in.Name, 1, 80)
	if err != nil {
		return model.WorkspaceDetail{}, err
	}
	w, err := s.repo.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return model.WorkspaceDetail{}, s.notFoundOrInternal(ctx, "get workspace", err)
	}
	w.Name, w.UpdatedAt = name, s.now()
	if err := s.repo.UpdateWorkspace(ctx, w); err != nil {
		return model.WorkspaceDetail{}, s.notFoundOrInternal(ctx, "update workspace", err)
	}
	return s.workspaceDetail(ctx, workspaceID, role)
}

// DeleteWorkspace borra el workspace y todo su contenido (owner).
func (s *Service) DeleteWorkspace(ctx context.Context, p Principal, workspaceID string) error {
	if _, err := s.workspaceAccess(ctx, p.UserID, workspaceID, model.RoleOwner); err != nil {
		return err
	}
	if err := s.repo.DeleteWorkspace(ctx, workspaceID); err != nil {
		return s.notFoundOrInternal(ctx, "delete workspace", err)
	}
	return nil
}

// ---- miembros ----

// ListMembers devuelve los miembros (viewer+).
func (s *Service) ListMembers(ctx context.Context, p Principal, workspaceID string) ([]model.MemberWithUser, error) {
	if _, err := s.workspaceAccess(ctx, p.UserID, workspaceID, ""); err != nil {
		return nil, err
	}
	ms, err := s.repo.ListMembers(ctx, workspaceID)
	if err != nil {
		return nil, s.internal(ctx, "list members", err)
	}
	return ms, nil
}

// RoleInput es el cuerpo del cambio de rol.
type RoleInput struct {
	Role string `json:"role"`
}

// ChangeMemberRole cambia el rol de un miembro (owner). Nunca deja el workspace sin owner.
func (s *Service) ChangeMemberRole(ctx context.Context, p Principal, workspaceID, userID string, in RoleInput) (model.MemberWithUser, error) {
	if _, err := s.workspaceAccess(ctx, p.UserID, workspaceID, model.RoleOwner); err != nil {
		return model.MemberWithUser{}, err
	}
	role := model.Role(in.Role)
	if !role.Valid() {
		return model.MemberWithUser{}, invalid("role: debe ser owner, admin, member o viewer")
	}
	if !model.ValidUUID(userID) {
		return model.MemberWithUser{}, model.ErrNotFound
	}
	cur, err := s.repo.GetMember(ctx, workspaceID, userID)
	if err != nil {
		return model.MemberWithUser{}, s.notFoundOrInternal(ctx, "get member", err)
	}
	now := s.now()
	act := model.Activity{WorkspaceID: workspaceID, ActorID: p.UserID, Action: "member.role_changed", CreatedAt: now,
		Data: map[string]any{"user_id": userID, "from": string(cur.Role), "to": string(role)}}
	if err := s.repo.ChangeMemberRole(ctx, workspaceID, userID, role, act); err != nil {
		return model.MemberWithUser{}, s.notFoundOrInternal(ctx, "change role", err)
	}
	return s.findMember(ctx, workspaceID, userID)
}

func (s *Service) findMember(ctx context.Context, workspaceID, userID string) (model.MemberWithUser, error) {
	ms, err := s.repo.ListMembers(ctx, workspaceID)
	if err != nil {
		return model.MemberWithUser{}, s.internal(ctx, "list members", err)
	}
	for _, m := range ms {
		if m.User.ID == userID {
			return m, nil
		}
	}
	return model.MemberWithUser{}, model.ErrNotFound
}

// RemoveMember quita a un miembro: admin+ puede quitar a no-owners; quitar owners exige owner;
// cualquiera puede salir (quitarse a sí mismo) salvo el último owner.
func (s *Service) RemoveMember(ctx context.Context, p Principal, workspaceID, userID string) error {
	role, err := s.workspaceAccess(ctx, p.UserID, workspaceID, "")
	if err != nil {
		return err
	}
	if !model.ValidUUID(userID) {
		return model.ErrNotFound
	}
	if userID != p.UserID {
		if err := require(role, model.RoleAdmin); err != nil {
			return err
		}
		target, err := s.repo.GetMember(ctx, workspaceID, userID)
		if err != nil {
			return s.notFoundOrInternal(ctx, "get member", err)
		}
		if target.Role == model.RoleOwner && role != model.RoleOwner {
			return model.ErrForbidden
		}
	}
	act := model.Activity{WorkspaceID: workspaceID, ActorID: p.UserID, Action: "member.removed", CreatedAt: s.now(),
		Data: map[string]any{"user_id": userID}}
	if err := s.repo.RemoveMember(ctx, workspaceID, userID, act); err != nil {
		return s.notFoundOrInternal(ctx, "remove member", err)
	}
	return nil
}

// ---- invitaciones ----

// InvitationInput es el cuerpo de una invitación.
type InvitationInput struct {
	Email string `json:"email"`
	Role  string `json:"role"`
}

// InvitationCreated es la respuesta de crear invitación: el token solo viaja aquí, dentro de accept_url.
type InvitationCreated struct {
	ID        string     `json:"id"`
	Email     string     `json:"email"`
	Role      model.Role `json:"role"`
	ExpiresAt time.Time  `json:"expires_at"`
	AcceptURL string     `json:"accept_url"`
}

// CreateInvitation invita un correo (admin+). Re-invitar revoca la invitación pendiente anterior.
func (s *Service) CreateInvitation(ctx context.Context, p Principal, workspaceID string, in InvitationInput) (InvitationCreated, error) {
	if _, err := s.workspaceAccess(ctx, p.UserID, workspaceID, model.RoleAdmin); err != nil {
		return InvitationCreated{}, err
	}
	email, err := normalizeEmail(in.Email)
	if err != nil {
		return InvitationCreated{}, err
	}
	role := model.Role(in.Role)
	if role != model.RoleAdmin && role != model.RoleMember && role != model.RoleViewer {
		return InvitationCreated{}, invalid("role: debe ser admin, member o viewer")
	}
	member, err := s.repo.IsMemberEmail(ctx, workspaceID, email)
	if err != nil {
		return InvitationCreated{}, s.internal(ctx, "is member email", err)
	}
	if member {
		return InvitationCreated{}, model.ErrAlreadyMember
	}
	now := s.now()
	token := auth.RandomToken(32)
	inv := model.Invitation{
		ID: model.NewID(), WorkspaceID: workspaceID, Email: email, Role: role, TokenHash: auth.SHA256(token),
		InvitedBy: p.UserID, CreatedAt: now, ExpiresAt: now.Add(InvitationTTL),
	}
	if err := s.repo.CreateInvitation(ctx, inv, now); err != nil {
		return InvitationCreated{}, s.internal(ctx, "create invitation", err)
	}
	return InvitationCreated{ID: inv.ID, Email: inv.Email, Role: inv.Role, ExpiresAt: inv.ExpiresAt,
		AcceptURL: s.cfg.PublicWebURL + "/invite#token=" + token}, nil
}

// ListInvitations devuelve las invitaciones pendientes (admin+), sin token.
func (s *Service) ListInvitations(ctx context.Context, p Principal, workspaceID string) ([]model.Invitation, error) {
	if _, err := s.workspaceAccess(ctx, p.UserID, workspaceID, model.RoleAdmin); err != nil {
		return nil, err
	}
	invs, err := s.repo.ListPendingInvitations(ctx, workspaceID, s.now())
	if err != nil {
		return nil, s.internal(ctx, "list invitations", err)
	}
	return invs, nil
}

// RevokeInvitation revoca una invitación del workspace (admin+).
func (s *Service) RevokeInvitation(ctx context.Context, p Principal, workspaceID, invitationID string) error {
	if _, err := s.workspaceAccess(ctx, p.UserID, workspaceID, model.RoleAdmin); err != nil {
		return err
	}
	if !model.ValidUUID(invitationID) {
		return model.ErrNotFound
	}
	inv, err := s.repo.GetInvitation(ctx, invitationID)
	if err != nil {
		return s.notFoundOrInternal(ctx, "get invitation", err)
	}
	if inv.WorkspaceID != workspaceID {
		return model.ErrNotFound
	}
	if err := s.repo.RevokeInvitation(ctx, invitationID, s.now()); err != nil {
		return s.notFoundOrInternal(ctx, "revoke invitation", err)
	}
	return nil
}

// AcceptInput es el cuerpo de aceptar invitación.
type AcceptInput struct {
	Token string `json:"token"`
}

// AcceptResult es la respuesta de aceptar invitación.
type AcceptResult struct {
	WorkspaceID string     `json:"workspace_id"`
	Role        model.Role `json:"role"`
}

// AcceptInvitation acepta una invitación si el correo del usuario coincide (sin mayúsculas).
func (s *Service) AcceptInvitation(ctx context.Context, p Principal, in AcceptInput) (AcceptResult, error) {
	if in.Token == "" || len(in.Token) > 256 {
		return AcceptResult{}, model.ErrInvitationNotFound
	}
	inv, err := s.repo.GetInvitationByTokenHash(ctx, auth.SHA256(in.Token))
	if errors.Is(err, model.ErrNotFound) {
		return AcceptResult{}, model.ErrInvitationNotFound
	}
	if err != nil {
		return AcceptResult{}, s.internal(ctx, "get invitation", err)
	}
	now := s.now()
	if !inv.Pending(now) {
		return AcceptResult{}, model.ErrInvitationNotFound
	}
	user, err := s.repo.GetUser(ctx, p.UserID)
	if err != nil {
		return AcceptResult{}, s.notFoundOrInternal(ctx, "get user", err)
	}
	if !auth.ConstantTimeEqual(normalizeLower(user.Email), normalizeLower(inv.Email)) {
		return AcceptResult{}, model.ErrInvitationEmailMismatch
	}
	m, err := s.repo.AcceptInvitation(ctx, inv.ID, p.UserID, now)
	if err != nil {
		return AcceptResult{}, s.notFoundOrInternal(ctx, "accept invitation", err)
	}
	return AcceptResult{WorkspaceID: m.WorkspaceID, Role: m.Role}, nil
}
