# tasks-api — backend de SpeedyTasks (fase 1)

SpeedyTasks es un tablero de tareas tipo kanban para equipos. `tasks-api` es su backend en Go:
cuentas con Google (OAuth 2.0 + PKCE + OIDC), espacios de trabajo, miembros con roles, invitaciones,
proyectos, columnas, etiquetas, tareas con responsables, filtros y "Mis tareas". Toda acción de tareas,
proyectos y miembros se registra en la tabla `activity` (en fase 1 solo se escribe).

- Go 1.24, `net/http` con patrones de Go 1.22, logs JSON con `log/slog`.
- PostgreSQL 16 con `github.com/jackc/pgx/v5`; migraciones SQL embebidas e idempotentes (`schema_migrations`).
- Sin otras dependencias: JWT HS256, verificación RS256 de `id_token` con JWKS, PKCE y cookies firmadas
  están implementados con la biblioteca estándar.
- El código vive en [`tasks-api/`](tasks-api) (módulo `github.com/speedygo-app2/tasks-api`).

## Despliegue

La SPA (`tasks-web`, nginx) sirve `/` y hace proxy de `/api/*` → `tasks-api:8040/*` quitando `/api`.
El navegador ve la API en `/api/v1/...`; la API escucha en `/v1/...` (mismo origen, sin CORS).
Las cookies se emiten con `COOKIE_PATH` (por defecto `/api/v1/auth`).

Imagen: `ghcr.io/speedygo-app2/tasks-api` (`:main`, `:sha-<commit>`, `:<tag>`), publicada por
`.github/workflows/image.yml`. Usuario no root (uid 10040), puerto 8040, healthcheck en `/health/ready`.

## Variables de entorno

| Variable | Obligatoria | Por defecto | Notas |
|---|---|---|---|
| `APP_ENV` | no | `development` | `development`, `test`, `staging`, `production` |
| `APP_PORT` | no | `8040` | |
| `DATABASE_URL` | sí | | Postgres |
| `MIGRATE_ON_START` | no | `true` | aplica las migraciones embebidas al arrancar |
| `PUBLIC_WEB_URL` | sí | | origen de la SPA, p. ej. `https://tareas.example.com` (sin `/` final) |
| `GOOGLE_CLIENT_ID` | sí (salvo dev-login) | | |
| `GOOGLE_CLIENT_SECRET` | sí (salvo dev-login) | | |
| `GOOGLE_REDIRECT_URL` | sí (salvo dev-login) | | `https://tareas.example.com/api/v1/auth/google/callback` |
| `ACCESS_TOKEN_SECRET` | sí | | ≥ 32 bytes; firma HS256 y (sub-llave derivada) la cookie OAuth |
| `ACCESS_TOKEN_TTL` | no | `15m` | |
| `REFRESH_TOKEN_TTL` | no | `720h` | deslizante |
| `SESSION_MAX_AGE` | no | `2160h` | tope absoluto de la sesión |
| `ALLOWED_EMAIL_DOMAINS` | no | vacío = cualquiera | lista separada por comas, sin mayúsculas |
| `COOKIE_PATH` | no | `/api/v1/auth` | |
| `COOKIE_SECURE` | no | `true` | `false` solo con `APP_ENV` `development`/`test` |
| `DEV_LOGIN_ENABLED` | no | `false` | solo con `APP_ENV` `development`/`test`; si no, el arranque falla |
| `ENABLE_SWAGGER` | no | `false` | sirve `GET /swagger/openapi.json`; nunca en `production` |

El servicio valida toda la configuración antes de abrir el puerto. Si falta algo, registra el **nombre**
de la variable (nunca el valor) y termina con código ≠ 0. Ver [`tasks-api/.env.example`](tasks-api/.env.example).

## Correr en local (con dev-login)

```bash
# 1. PostgreSQL 16
docker run -d --name speedytasks-db -p 5432:5432 \
  -e POSTGRES_USER=speedytasks -e POSTGRES_PASSWORD=speedytasks -e POSTGRES_DB=speedytasks postgres:16-alpine

# 2. Configuración
cd tasks-api
cp .env.example .env            # DEV_LOGIN_ENABLED=true, COOKIE_SECURE=false
set -a; . ./.env; set +a

# 3. Arrancar (go.sum no se versiona: tidy lo genera)
go mod tidy
go run ./cmd/tasks-api
```

Probar sin Google:

```bash
# Login de desarrollo: crea/usa el usuario "dev:<email>", deja la cookie st_refresh y devuelve el access token
curl -s -c jar.txt -X POST localhost:8040/v1/auth/dev-login \
  -H 'Content-Type: application/json' -d '{"email":"ana@example.com","name":"Ana"}'

TOKEN=...   # access_token de la respuesta
curl -s localhost:8040/v1/me -H "Authorization: Bearer $TOKEN"
curl -s -X POST localhost:8040/v1/workspaces -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"name":"SpeedyGo"}'

# Renovar (rota la cookie): exige la cabecera CSRF
curl -s -b jar.txt -c jar.txt -X POST localhost:8040/v1/auth/refresh -H 'X-Requested-With: speedytasks'
```

Con la SPA en `vite` (proxy `/api` → `http://localhost:8040`), usa `PUBLIC_WEB_URL=http://localhost:5173`.

Pruebas (sin red ni base de datos: repositorio en memoria, `httptest` y un servidor falso de Google):

```bash
cd tasks-api && go mod tidy && go vet ./... && go test ./... -count=1
```

## Autenticación

1. `GET /v1/auth/google/start?return_to=/ruta` → 302 a Google con `state`, `nonce` y PKCE S256. Los tres
   valores van en la cookie firmada `st_oauth` (HMAC-SHA256, 10 min, `Path=COOKIE_PATH/google`).
   `return_to` solo se acepta si es una ruta relativa (`/…`, no `//`, sin `\`); si no, `/`.
2. `GET /v1/auth/google/callback` → verifica `state` (tiempo constante), canjea el código, verifica el
   `id_token` (RS256 con JWKS cacheada; `iss`, `aud`, `exp`, `nonce`, `email_verified`), aplica
   `ALLOWED_EMAIL_DOMAINS`, crea la sesión y deja `st_refresh` (HttpOnly, SameSite=Strict).
   Redirige a `PUBLIC_WEB_URL/auth/callback?return_to=…` o a `PUBLIC_WEB_URL/login?error=<código>`
   (`oauth_state`, `oauth_exchange`, `oauth_token`, `domain_not_allowed`, `internal`).
3. `POST /v1/auth/refresh` (cabecera `X-Requested-With: speedytasks`) → `{access_token, token_type, expires_in, user}`
   y rota la cookie. Presentar el refresh token anterior revoca la sesión.
4. `POST /v1/auth/logout` (misma cabecera) → 204.

El access token (JWT HS256, `iss=speedytasks`, `sub`, `sid`) se envía como `Authorization: Bearer` y se
invalida si la sesión se revoca (comprobación con caché de 30 s). El refresh token es opaco
(`str_<id>.<secreto>`) y en la base de datos solo se guarda su SHA-256.

## Endpoints

Errores en `application/problem+json`: `{type, title, status, code, detail?}`. Cuerpos JSON de máximo 1 MiB;
campos desconocidos → 400 `invalid_input`. Sin membresía en el workspace del recurso → **404**; con rol
insuficiente → 403 `forbidden`.

| Método y ruta | Rol mínimo | Notas |
|---|---|---|
| `GET /health/live`, `GET /health/ready` | — | 204 / 503 (BD en 2 s) |
| `GET /v1/auth/google/start`, `GET /v1/auth/google/callback` | — | |
| `POST /v1/auth/refresh`, `POST /v1/auth/logout` | — | cabecera CSRF |
| `POST /v1/auth/dev-login` | — | solo si `DEV_LOGIN_ENABLED` |
| `GET /v1/me` | autenticado | |
| `GET /v1/workspaces`, `POST /v1/workspaces` | autenticado | el creador queda owner |
| `GET /v1/workspaces/{wid}` | viewer | incluye `role` y `member_count` |
| `PATCH /v1/workspaces/{wid}` | admin | `{name}` |
| `DELETE /v1/workspaces/{wid}` | owner | |
| `GET /v1/workspaces/{wid}/members` | viewer | |
| `PATCH /v1/workspaces/{wid}/members/{uid}` | owner | `{role}`; 409 `last_owner` |
| `DELETE /v1/workspaces/{wid}/members/{uid}` | admin (o uno mismo) | quitar owners exige owner; 409 `last_owner` |
| `POST /v1/workspaces/{wid}/invitations` | admin | `{email, role}` → `accept_url` con el token (único momento en que se ve) |
| `GET /v1/workspaces/{wid}/invitations` | admin | pendientes |
| `DELETE /v1/workspaces/{wid}/invitations/{iid}` | admin | |
| `POST /v1/invitations/accept` | autenticado | `{token}`; 403 `invitation_email_mismatch`, 404 `invitation_not_found` |
| `GET /v1/workspaces/{wid}/projects?include_archived=` | viewer | con `task_count` y `open_task_count` |
| `POST /v1/workspaces/{wid}/projects` | admin | crea 4 columnas; 409 `duplicate_key` |
| `GET /v1/workspaces/{wid}/my-tasks?include_done=` | viewer | ordenadas por vencimiento |
| `GET /v1/projects/{pid}` | viewer | `{project, columns, labels, members, role}` |
| `PATCH /v1/projects/{pid}`, `DELETE /v1/projects/{pid}` | admin | |
| `POST /v1/projects/{pid}/columns` | admin | máx. 20 (409 `limit_reached`) |
| `PATCH /v1/columns/{cid}`, `DELETE /v1/columns/{cid}` | admin | `after_column_id`; 409 `column_not_empty` / `last_column` |
| `POST /v1/projects/{pid}/labels` | member | máx. 100; 409 `duplicate_label` |
| `PATCH /v1/labels/{lid}`, `DELETE /v1/labels/{lid}` | member | |
| `GET /v1/projects/{pid}/tasks` | viewer | filtros `assignee`, `label`, `column`, `priority`, `due`, `q`, `archived` |
| `POST /v1/projects/{pid}/tasks` | member | número consecutivo atómico, al final de la columna |
| `GET /v1/tasks/{tid}` | viewer | |
| `PATCH /v1/tasks/{tid}` | member | `version` obligatorio (409 `version_conflict`); `null` borra fechas/estimación |
| `POST /v1/tasks/{tid}/move` | member | `{column_id, after_task_id}`; posición fraccional con renumeración |
| `DELETE /v1/tasks/{tid}` | member (propias) / admin | |

Referencias de otro proyecto/workspace (`column_id`, `label_ids`, `assignee_ids`, `after_*`) → 422 `invalid_reference`.

## Estructura

```
tasks-api/
  cmd/tasks-api/              arranque, configuración, señal y cierre ordenado
  internal/config             variables de entorno
  internal/auth               JWT HS256, refresh tokens, cookies firmadas, PKCE, cliente Google + JWKS
  internal/model              tipos de dominio y errores con código estable
  internal/controller         casos de uso y autorización
  internal/repository         interfaz de persistencia
  internal/repository/postgres  pgx v5 + migraciones embebidas
  internal/repository/memory  implementación en memoria (solo pruebas)
  internal/handler/http       rutas y middlewares (correlation id, recover, límite de cuerpo, auth, logs)
```
