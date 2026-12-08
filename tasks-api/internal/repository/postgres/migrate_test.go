package postgres

import (
	"io/fs"
	"strings"
	"testing"
)

// Comprueba que la migración está embebida y declara las tablas e índices exigidos (sin BD).
func TestEmbeddedMigration(t *testing.T) {
	files, err := fs.Glob(migrationsFS, "migrations/*.sql")
	if err != nil || len(files) == 0 || files[0] != "migrations/0001_init.sql" {
		t.Fatalf("migraciones: %v %v", files, err)
	}
	raw, _ := migrationsFS.ReadFile(files[0])
	sql := string(raw)
	for _, want := range []string{
		"CREATE TABLE users", "CREATE TABLE sessions", "CREATE TABLE workspaces", "CREATE TABLE workspace_members",
		"CREATE TABLE invitations", "CREATE TABLE projects", "CREATE TABLE board_columns", "CREATE TABLE labels",
		"CREATE TABLE tasks", "CREATE TABLE task_assignees", "CREATE TABLE task_labels", "CREATE TABLE activity",
		"ON users (lower(email))", "ON labels (project_id, lower(name))", "ON tasks (project_id, column_id, position)",
		"ON task_assignees (user_id)", "ON activity (project_id, created_at DESC)", "UNIQUE (workspace_id, key)",
		"UNIQUE (project_id, number)", "due_date >= start_date",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("falta %q", want)
		}
	}
}
