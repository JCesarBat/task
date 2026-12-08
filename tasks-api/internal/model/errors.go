package model

import "net/http"

// Error es un error de dominio con código estable, mapeable a problem+json.
type Error struct {
	Status int
	Code   string
	Title  string
	Detail string
}

func (e *Error) Error() string {
	if e.Detail != "" {
		return e.Code + ": " + e.Detail
	}
	return e.Code
}

// WithDetail devuelve una copia del error con detalle para el usuario.
func (e *Error) WithDetail(detail string) *Error {
	c := *e
	c.Detail = detail
	return &c
}

// Is permite errors.Is(err, ErrX) aunque err sea una copia con detalle.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Code == e.Code && t.Status == e.Status
}

// Errores estables.
var (
	ErrNotFound                = &Error{Status: http.StatusNotFound, Code: "not_found", Title: "Recurso no encontrado"}
	ErrForbidden               = &Error{Status: http.StatusForbidden, Code: "forbidden", Title: "No tienes permiso para realizar esta acción"}
	ErrUnauthorized            = &Error{Status: http.StatusUnauthorized, Code: "unauthorized", Title: "Autenticación requerida"}
	ErrInvalidSession          = &Error{Status: http.StatusUnauthorized, Code: "invalid_session", Title: "Sesión no válida"}
	ErrCSRF                    = &Error{Status: http.StatusForbidden, Code: "csrf_required", Title: "Falta la cabecera de protección CSRF"}
	ErrInvalidInput            = &Error{Status: http.StatusBadRequest, Code: "invalid_input", Title: "Datos no válidos"}
	ErrPayloadTooLarge         = &Error{Status: http.StatusRequestEntityTooLarge, Code: "payload_too_large", Title: "El cuerpo de la petición es demasiado grande"}
	ErrInvalidReference        = &Error{Status: http.StatusUnprocessableEntity, Code: "invalid_reference", Title: "Referencia no válida"}
	ErrVersionConflict         = &Error{Status: http.StatusConflict, Code: "version_conflict", Title: "La tarea fue modificada por otra persona; recárgala"}
	ErrLastOwner               = &Error{Status: http.StatusConflict, Code: "last_owner", Title: "El espacio de trabajo debe tener al menos un propietario"}
	ErrAlreadyMember           = &Error{Status: http.StatusConflict, Code: "already_member", Title: "La persona ya es miembro del espacio de trabajo"}
	ErrDuplicateKey            = &Error{Status: http.StatusConflict, Code: "duplicate_key", Title: "Ya existe un proyecto con esa clave"}
	ErrDuplicateLabel          = &Error{Status: http.StatusConflict, Code: "duplicate_label", Title: "Ya existe una etiqueta con ese nombre"}
	ErrColumnNotEmpty          = &Error{Status: http.StatusConflict, Code: "column_not_empty", Title: "La columna tiene tareas"}
	ErrLastColumn              = &Error{Status: http.StatusConflict, Code: "last_column", Title: "No se puede borrar la única columna"}
	ErrLimitReached            = &Error{Status: http.StatusConflict, Code: "limit_reached", Title: "Se alcanzó el límite permitido"}
	ErrInvitationNotFound      = &Error{Status: http.StatusNotFound, Code: "invitation_not_found", Title: "Invitación no encontrada o caducada"}
	ErrInvitationEmailMismatch = &Error{Status: http.StatusForbidden, Code: "invitation_email_mismatch", Title: "La invitación es para otro correo"}
	ErrDomainNotAllowed        = &Error{Status: http.StatusForbidden, Code: "domain_not_allowed", Title: "El dominio del correo no está permitido"}
	ErrInternal                = &Error{Status: http.StatusInternalServerError, Code: "internal", Title: "Error interno"}
	ErrUnavailable             = &Error{Status: http.StatusServiceUnavailable, Code: "unavailable", Title: "Servicio no disponible"}
)
