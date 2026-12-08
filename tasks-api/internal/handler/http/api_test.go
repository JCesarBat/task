package httphandler_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/speedygo-app2/tasks-api/internal/controller"
	"github.com/speedygo-app2/tasks-api/internal/model"
)

func TestHealthAndCorrelation(t *testing.T) {
	e := newEnv(t)
	expect(t, e.call("GET", "/health/live", "", nil), http.StatusNoContent)
	expect(t, e.call("GET", "/health/ready", "", nil), http.StatusNoContent)
	rec := e.call("GET", "/v1/me", "", nil, func(r *http.Request) { r.Header.Set("X-Correlation-ID", "abc-123") })
	if rec.Header().Get("X-Correlation-ID") != "abc-123" {
		t.Fatal("correlation id no propagado")
	}
	rec = e.call("GET", "/v1/me", "", nil, func(r *http.Request) { r.Header.Set("X-Correlation-ID", "mal valor<script>") })
	if v := rec.Header().Get("X-Correlation-ID"); len(v) != 32 {
		t.Fatalf("correlation id no regenerado: %q", v)
	}
	expectProblem(t, e.call("GET", "/v1/nada", "", nil), http.StatusNotFound, "not_found")
}

func TestJSONBodyValidation(t *testing.T) {
	e := newEnv(t)
	u := e.login("ana@example.com")
	expectProblem(t, e.call("POST", "/v1/workspaces", u.token, `{"name":"A","extra":1}`), http.StatusBadRequest, "invalid_input")
	expectProblem(t, e.call("POST", "/v1/workspaces", u.token, `{"name":`), http.StatusBadRequest, "invalid_input")
	expectProblem(t, e.call("POST", "/v1/workspaces", u.token, `{"name":"A"}{"name":"B"}`), http.StatusBadRequest, "invalid_input")
	expectProblem(t, e.call("POST", "/v1/workspaces", u.token, `{"name":""}`), http.StatusBadRequest, "invalid_input")
	expectProblem(t, e.call("POST", "/v1/workspaces", u.token, `{"name":"`+strings.Repeat("x", 81)+`"}`), http.StatusBadRequest, "invalid_input")
	big := `{"name":"` + strings.Repeat("x", 1<<20) + `"}`
	expectProblem(t, e.call("POST", "/v1/workspaces", u.token, big), http.StatusRequestEntityTooLarge, "payload_too_large")
	expectProblem(t, e.call("GET", "/v1/workspaces/no-es-uuid", u.token, nil), http.StatusNotFound, "not_found")
}

func TestWorkspaceBasics(t *testing.T) {
	e := newEnv(t)
	a := e.login("ana@example.com")
	wid := e.workspace(a, "SpeedyGo")
	list := decodeAs[[]model.WorkspaceWithRole](t, e.call("GET", "/v1/workspaces", a.token, nil))
	if len(list) != 1 || list[0].ID != wid || list[0].Role != model.RoleOwner {
		t.Fatalf("lista: %+v", list)
	}
	rec := e.call("PATCH", "/v1/workspaces/"+wid, a.token, map[string]string{"name": "SpeedyGo Obras"})
	expect(t, rec, http.StatusOK)
	d := decodeAs[model.WorkspaceDetail](t, rec)
	if d.Name != "SpeedyGo Obras" || d.MemberCount != 1 || d.Role != model.RoleOwner {
		t.Fatalf("detalle: %+v", d)
	}
	b := e.project(a, wid, "SPG")
	if len(b.Columns) != 4 || b.Columns[0].Name != "Por hacer" || b.Columns[0].Position != 1000 ||
		b.Columns[3].Name != "Hecho" || !b.Columns[3].IsDone || b.Columns[3].Position != 4000 {
		t.Fatalf("columnas por defecto: %+v", b.Columns)
	}
	expectProblem(t, e.call("POST", "/v1/workspaces/"+wid+"/projects", a.token, map[string]string{"name": "Otro", "key": "SPG"}),
		http.StatusConflict, "duplicate_key")
	expectProblem(t, e.call("POST", "/v1/workspaces/"+wid+"/projects", a.token, map[string]string{"name": "Otro", "key": "1AB"}),
		http.StatusBadRequest, "invalid_input")
	expect(t, e.call("DELETE", "/v1/workspaces/"+wid, a.token, nil), http.StatusNoContent)
	expect(t, e.call("GET", "/v1/projects/"+b.Project.ID, a.token, nil), http.StatusNotFound)
}

// fixture crea owner A con workspace, proyecto, etiqueta y una tarea, y un usuario externo B.
type fixture struct {
	e      *env
	a, out user
	wid    string
	board  controller.Board
	label  model.Label
	taskA  model.Task
	todo   string
	doing  string
	done   string
	review string
}

func newFixture(t *testing.T) *fixture {
	e := newEnv(t)
	f := &fixture{e: e, a: e.login("ana@example.com"), out: e.login("intruso@example.com")}
	f.wid = e.workspace(f.a, "SpeedyGo")
	f.board = e.project(f.a, f.wid, "SPG")
	f.todo, f.doing, f.review, f.done = f.board.Columns[0].ID, f.board.Columns[1].ID, f.board.Columns[2].ID, f.board.Columns[3].ID
	f.label = e.label(f.a, f.board.Project.ID, "Urgente")
	f.taskA = e.task(f.a, f.board.Project.ID, map[string]any{"title": "Tarea de Ana"})
	return f
}

func TestNonMemberGets404Everywhere(t *testing.T) {
	f := newFixture(t)
	e, o := f.e, f.out
	pid, tid := f.board.Project.ID, f.taskA.ID
	checks := []struct {
		method, path string
		body         any
	}{
		{"GET", "/v1/workspaces/" + f.wid, nil},
		{"PATCH", "/v1/workspaces/" + f.wid, map[string]string{"name": "x"}},
		{"DELETE", "/v1/workspaces/" + f.wid, nil},
		{"GET", "/v1/workspaces/" + f.wid + "/members", nil},
		{"GET", "/v1/workspaces/" + f.wid + "/projects", nil},
		{"GET", "/v1/workspaces/" + f.wid + "/my-tasks", nil},
		{"POST", "/v1/workspaces/" + f.wid + "/invitations", map[string]string{"email": "x@example.com", "role": "member"}},
		{"GET", "/v1/projects/" + pid, nil},
		{"PATCH", "/v1/projects/" + pid, map[string]any{"name": "x"}},
		{"DELETE", "/v1/projects/" + pid, nil},
		{"GET", "/v1/projects/" + pid + "/tasks", nil},
		{"POST", "/v1/projects/" + pid + "/tasks", map[string]any{"title": "x"}},
		{"POST", "/v1/projects/" + pid + "/columns", map[string]any{"name": "x"}},
		{"POST", "/v1/projects/" + pid + "/labels", map[string]any{"name": "x", "color": "#000000"}},
		{"GET", "/v1/tasks/" + tid, nil},
		{"PATCH", "/v1/tasks/" + tid, map[string]any{"title": "x", "version": 1}},
		{"POST", "/v1/tasks/" + tid + "/move", map[string]any{"column_id": f.doing, "after_task_id": nil}},
		{"DELETE", "/v1/tasks/" + tid, nil},
		{"PATCH", "/v1/columns/" + f.todo, map[string]any{"name": "x"}},
		{"DELETE", "/v1/columns/" + f.todo, nil},
		{"PATCH", "/v1/labels/" + f.label.ID, map[string]any{"name": "x"}},
		{"DELETE", "/v1/labels/" + f.label.ID, nil},
	}
	for _, c := range checks {
		rec := e.call(c.method, c.path, o.token, c.body)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s %s: %d (se esperaba 404)", c.method, c.path, rec.Code)
		}
	}
	// Recursos inexistentes devuelven lo mismo.
	expectProblem(t, e.call("GET", "/v1/tasks/"+model.NewID(), o.token, nil), http.StatusNotFound, "not_found")
	// Nada cambió.
	expect(t, e.call("GET", "/v1/tasks/"+tid, f.a.token, nil), http.StatusOK)
}

func TestRolePermissions(t *testing.T) {
	f := newFixture(t)
	e, pid := f.e, f.board.Project.ID
	viewer := e.login("vero@example.com")
	member := e.login("mario@example.com")
	admin := e.login("adela@example.com")
	e.addMember(f.a, f.wid, viewer, "viewer")
	e.addMember(f.a, f.wid, member, "member")
	e.addMember(f.a, f.wid, admin, "admin")

	// viewer: ve, pero no crea.
	expect(t, e.call("GET", "/v1/projects/"+pid, viewer.token, nil), http.StatusOK)
	expect(t, e.call("GET", "/v1/tasks/"+f.taskA.ID, viewer.token, nil), http.StatusOK)
	expectProblem(t, e.call("POST", "/v1/projects/"+pid+"/tasks", viewer.token, map[string]any{"title": "x"}), http.StatusForbidden, "forbidden")
	expectProblem(t, e.call("POST", "/v1/projects/"+pid+"/labels", viewer.token, map[string]any{"name": "x", "color": "#000000"}), http.StatusForbidden, "forbidden")
	expectProblem(t, e.call("POST", "/v1/tasks/"+f.taskA.ID+"/move", viewer.token, map[string]any{"column_id": f.doing}), http.StatusForbidden, "forbidden")
	expectProblem(t, e.call("DELETE", "/v1/tasks/"+f.taskA.ID, viewer.token, nil), http.StatusForbidden, "forbidden")

	// member: crea tareas y etiquetas, no gestiona proyectos/columnas ni invita.
	own := e.task(member, pid, map[string]any{"title": "De Mario"})
	e.label(member, pid, "Mario")
	expectProblem(t, e.call("POST", "/v1/projects/"+pid+"/columns", member.token, map[string]any{"name": "x"}), http.StatusForbidden, "forbidden")
	expectProblem(t, e.call("PATCH", "/v1/projects/"+pid, member.token, map[string]any{"name": "x"}), http.StatusForbidden, "forbidden")
	expectProblem(t, e.call("POST", "/v1/workspaces/"+f.wid+"/projects", member.token, map[string]any{"name": "x", "key": "XX"}), http.StatusForbidden, "forbidden")
	expectProblem(t, e.call("POST", "/v1/workspaces/"+f.wid+"/invitations", member.token, map[string]any{"email": "z@example.com", "role": "viewer"}), http.StatusForbidden, "forbidden")
	// member no borra tareas ajenas, sí las propias.
	expectProblem(t, e.call("DELETE", "/v1/tasks/"+f.taskA.ID, member.token, nil), http.StatusForbidden, "forbidden")
	expect(t, e.call("DELETE", "/v1/tasks/"+own.ID, member.token, nil), http.StatusNoContent)

	// admin: borra tareas ajenas, gestiona columnas, pero no cambia roles ni borra el workspace.
	other := e.task(member, pid, map[string]any{"title": "Otra de Mario"})
	expect(t, e.call("DELETE", "/v1/tasks/"+other.ID, admin.token, nil), http.StatusNoContent)
	expect(t, e.call("POST", "/v1/projects/"+pid+"/columns", admin.token, map[string]any{"name": "Bloqueado"}), http.StatusCreated)
	expectProblem(t, e.call("PATCH", "/v1/workspaces/"+f.wid+"/members/"+member.id, admin.token, map[string]any{"role": "admin"}), http.StatusForbidden, "forbidden")
	expectProblem(t, e.call("DELETE", "/v1/workspaces/"+f.wid, admin.token, nil), http.StatusForbidden, "forbidden")
	expectProblem(t, e.call("DELETE", "/v1/workspaces/"+f.wid+"/members/"+f.a.id, admin.token, nil), http.StatusForbidden, "forbidden")
	expect(t, e.call("DELETE", "/v1/workspaces/"+f.wid+"/members/"+viewer.id, admin.token, nil), http.StatusNoContent)
	expect(t, e.call("GET", "/v1/projects/"+pid, viewer.token, nil), http.StatusNotFound)

	// member puede salir por sí mismo.
	expect(t, e.call("DELETE", "/v1/workspaces/"+f.wid+"/members/"+member.id, member.token, nil), http.StatusNoContent)
}

func TestLastOwner(t *testing.T) {
	f := newFixture(t)
	e := f.e
	expectProblem(t, e.call("DELETE", "/v1/workspaces/"+f.wid+"/members/"+f.a.id, f.a.token, nil), http.StatusConflict, "last_owner")
	expectProblem(t, e.call("PATCH", "/v1/workspaces/"+f.wid+"/members/"+f.a.id, f.a.token, map[string]any{"role": "admin"}), http.StatusConflict, "last_owner")

	b := e.login("beto@example.com")
	e.addMember(f.a, f.wid, b, "member")
	rec := e.call("PATCH", "/v1/workspaces/"+f.wid+"/members/"+b.id, f.a.token, map[string]any{"role": "owner"})
	expect(t, rec, http.StatusOK)
	if m := decodeAs[model.MemberWithUser](t, rec); m.Role != model.RoleOwner || m.User.ID != b.id {
		t.Fatalf("miembro: %+v", m)
	}
	// Con dos owners, A puede salir; B queda como único owner.
	expect(t, e.call("DELETE", "/v1/workspaces/"+f.wid+"/members/"+f.a.id, f.a.token, nil), http.StatusNoContent)
	expectProblem(t, e.call("PATCH", "/v1/workspaces/"+f.wid+"/members/"+b.id, b.token, map[string]any{"role": "viewer"}), http.StatusConflict, "last_owner")
	expect(t, e.call("GET", "/v1/workspaces/"+f.wid, f.a.token, nil), http.StatusNotFound)
}

func TestCreateTaskNumbersAndDefaults(t *testing.T) {
	f := newFixture(t)
	e, pid := f.e, f.board.Project.ID
	t2 := e.task(f.a, pid, map[string]any{"title": "Segunda"})
	t3 := e.task(f.a, pid, map[string]any{"title": "Tercera", "column_id": f.done, "priority": "high",
		"start_date": "2026-03-01", "due_date": "2026-03-20", "estimate_hours": 2.555, "description": "detalle"})
	if f.taskA.Number != 1 || t2.Number != 2 || t3.Number != 3 || t3.Key != "SPG-3" {
		t.Fatalf("números: %d %d %d %s", f.taskA.Number, t2.Number, t3.Number, t3.Key)
	}
	if f.taskA.ColumnID != f.todo || f.taskA.Priority != model.PriorityMedium || f.taskA.Version != 1 || f.taskA.Position != 1000 || t2.Position != 2000 {
		t.Fatalf("valores por defecto: %+v", f.taskA)
	}
	if t3.CompletedAt == nil || *t3.DueDate != "2026-03-20" || *t3.EstimateHours != 2.56 {
		t.Fatalf("tarea en Hecho: %+v", t3)
	}
	expectProblem(t, e.call("POST", "/v1/projects/"+pid+"/tasks", f.a.token, map[string]any{"title": "x", "start_date": "2026-03-10", "due_date": "2026-03-01"}), http.StatusBadRequest, "invalid_input")
	expectProblem(t, e.call("POST", "/v1/projects/"+pid+"/tasks", f.a.token, map[string]any{"title": "x", "due_date": "2026-02-30"}), http.StatusBadRequest, "invalid_input")
	expectProblem(t, e.call("POST", "/v1/projects/"+pid+"/tasks", f.a.token, map[string]any{"title": "x", "priority": "max"}), http.StatusBadRequest, "invalid_input")
	expectProblem(t, e.call("POST", "/v1/projects/"+pid+"/tasks", f.a.token, map[string]any{"title": "x", "estimate_hours": 10001}), http.StatusBadRequest, "invalid_input")
	// Borrar no reutiliza números.
	expect(t, e.call("DELETE", "/v1/tasks/"+t3.ID, f.a.token, nil), http.StatusNoContent)
	if t4 := e.task(f.a, pid, map[string]any{"title": "Cuarta"}); t4.Number != 4 {
		t.Fatalf("número tras borrar: %d", t4.Number)
	}
	acts := e.repo.Activities()
	seen := map[string]bool{}
	for _, a := range acts {
		seen[a.Action] = true
	}
	for _, want := range []string{"project.created", "task.created", "task.deleted"} {
		if !seen[want] {
			t.Fatalf("falta actividad %s", want)
		}
	}
}

func TestTaskFilters(t *testing.T) {
	f := newFixture(t)
	e, pid := f.e, f.board.Project.ID
	m := e.login("mario@example.com")
	e.addMember(f.a, f.wid, m, "member")
	expect(t, e.call("DELETE", "/v1/tasks/"+f.taskA.ID, f.a.token, nil), http.StatusNoContent)

	t1 := e.task(f.a, pid, map[string]any{"title": "Preparar informe mensual", "assignee_ids": []string{f.a.id}, "due_date": "2026-03-09", "priority": "high"})
	t2 := e.task(f.a, pid, map[string]any{"title": "Revisar contrato", "assignee_ids": []string{m.id}, "label_ids": []string{f.label.ID}, "due_date": "2026-03-10"})
	t3 := e.task(f.a, pid, map[string]any{"title": "Llamar al proveedor", "priority": "urgent", "due_date": "2026-03-13"})
	t4 := e.task(f.a, pid, map[string]any{"title": "INFORME de obra", "priority": "low"})
	t5 := e.task(f.a, pid, map[string]any{"title": "Vencida pero hecha", "assignee_ids": []string{f.a.id}, "due_date": "2026-03-01", "column_id": f.done})
	if len(t2.Labels) != 1 || t2.Labels[0].ID != f.label.ID || len(t2.Assignees) != 1 || t2.Assignees[0].ID != m.id {
		t.Fatalf("relaciones: %+v", t2)
	}
	n := func(ts ...model.Task) []int { return numbers(ts) }
	cases := []struct {
		q    string
		want []int
	}{
		{"", n(t1, t2, t3, t4, t5)},
		{"assignee=me", n(t1, t5)},
		{"assignee=none", n(t3, t4)},
		{"assignee=me&assignee=none", n(t1, t3, t4, t5)},
		{"assignee=" + m.id, n(t2)},
		{"label=" + f.label.ID, n(t2)},
		{"priority=urgent", n(t3)},
		{"priority=urgent&priority=low", n(t3, t4)},
		{"due=overdue", n(t1)},
		{"due=today", n(t2)},
		{"due=week", n(t2, t3)},
		{"due=none", n(t4)},
		{"q=informe", n(t1, t4)},
		{"q=%25", nil},
		{"assignee=none&priority=low", n(t4)},
		{"column=" + f.done, n(t5)},
	}
	for _, c := range cases {
		got := numbers(e.listTasks(f.a, pid, c.q))
		if !equal(got, c.want) && !(len(got) == 0 && len(c.want) == 0) {
			t.Errorf("filtro %q: %v, se esperaba %v", c.q, got, c.want)
		}
	}
	expectProblem(t, e.call("GET", "/v1/projects/"+pid+"/tasks?due=ayer", f.a.token, nil), http.StatusBadRequest, "invalid_input")
	expectProblem(t, e.call("GET", "/v1/projects/"+pid+"/tasks?assignee=nadie", f.a.token, nil), http.StatusBadRequest, "invalid_input")

	// Archivadas solo con archived=true.
	rec := e.call("PATCH", "/v1/tasks/"+t4.ID, f.a.token, map[string]any{"archived": true, "version": t4.Version})
	expect(t, rec, http.StatusOK)
	if !decodeAs[model.Task](t, rec).Archived {
		t.Fatal("no archivada")
	}
	if got := numbers(e.listTasks(f.a, pid, "archived=true")); !equal(got, n(t4)) {
		t.Fatalf("archivadas: %v", got)
	}
	if got := numbers(e.listTasks(f.a, pid, "q=informe")); !equal(got, n(t1)) {
		t.Fatalf("sin archivadas: %v", got)
	}

	// Mis tareas: solo las asignadas, sin hechas salvo include_done; ordenadas por vencimiento.
	rec = e.call("GET", "/v1/workspaces/"+f.wid+"/my-tasks", f.a.token, nil)
	expect(t, rec, http.StatusOK)
	mine := decodeAs[[]model.MyTask](t, rec)
	if len(mine) != 1 || mine[0].ID != t1.ID || mine[0].Project.Key != "SPG" || mine[0].Project.ID != pid || mine[0].ColumnName != "Por hacer" {
		t.Fatalf("mis tareas: %+v", mine)
	}
	mine = decodeAs[[]model.MyTask](t, e.call("GET", "/v1/workspaces/"+f.wid+"/my-tasks?include_done=true", f.a.token, nil))
	if len(mine) != 2 || mine[0].ID != t5.ID || mine[1].ID != t1.ID || mine[0].ColumnName != "Hecho" {
		t.Fatalf("mis tareas con hechas: %+v", mine)
	}
	// Quitar a Mario del workspace lo quita de los responsables.
	expect(t, e.call("DELETE", "/v1/workspaces/"+f.wid+"/members/"+m.id, f.a.token, nil), http.StatusNoContent)
	if got := decodeAs[model.Task](t, e.call("GET", "/v1/tasks/"+t2.ID, f.a.token, nil)); len(got.Assignees) != 0 {
		t.Fatalf("responsables tras quitar miembro: %+v", got.Assignees)
	}
}

func (e *env) move(u user, taskID, columnID string, after *string) *model.Task {
	e.t.Helper()
	body := map[string]any{"column_id": columnID, "after_task_id": nil}
	if after != nil {
		body["after_task_id"] = *after
	}
	rec := e.call("POST", "/v1/tasks/"+taskID+"/move", u.token, body)
	expect(e.t, rec, http.StatusOK)
	t := decodeAs[model.Task](e.t, rec)
	return &t
}

func TestMoveTasks(t *testing.T) {
	f := newFixture(t)
	e, pid, a := f.e, f.board.Project.ID, f.a
	ta, tb, tc := f.taskA, e.task(a, pid, map[string]any{"title": "B"}), e.task(a, pid, map[string]any{"title": "C"})

	moved := e.move(a, ta.ID, f.doing, nil)
	if moved.ColumnID != f.doing || moved.Version != 2 || moved.CompletedAt != nil {
		t.Fatalf("mover: %+v", moved)
	}
	e.move(a, tb.ID, f.doing, &ta.ID)
	e.move(a, tc.ID, f.doing, nil)
	if got := ids(e.listTasks(a, pid, "column="+f.doing)); !equal(got, []string{tc.ID, ta.ID, tb.ID}) {
		t.Fatalf("orden 1: %v", got)
	}
	e.move(a, tc.ID, f.doing, &ta.ID)
	if got := ids(e.listTasks(a, pid, "column="+f.doing)); !equal(got, []string{ta.ID, tc.ID, tb.ID}) {
		t.Fatalf("orden 2: %v", got)
	}
	// A "Hecho": completed_at; al sacarla se limpia.
	done := e.move(a, ta.ID, f.done, nil)
	if done.CompletedAt == nil || !done.CompletedAt.Equal(e.clock.Now()) {
		t.Fatalf("completed_at: %+v", done.CompletedAt)
	}
	e.clock.Advance(10 * time.Minute)
	again := e.move(a, ta.ID, f.done, nil)
	if !again.CompletedAt.Equal(*done.CompletedAt) {
		t.Fatal("completed_at no debe cambiar si ya estaba hecha")
	}
	back := e.move(a, ta.ID, f.todo, nil)
	if back.CompletedAt != nil {
		t.Fatal("completed_at debe limpiarse al salir de Hecho")
	}
	// PATCH de column_id a Hecho también marca completed_at.
	rec := e.call("PATCH", "/v1/tasks/"+tb.ID, a.token, map[string]any{"column_id": f.done, "version": 2})
	expect(t, rec, http.StatusOK)
	if p := decodeAs[model.Task](t, rec); p.CompletedAt == nil || p.ColumnID != f.done {
		t.Fatalf("patch column_id: %+v", p)
	}
	// after_task_id de otra columna → 422.
	expectProblem(t, e.call("POST", "/v1/tasks/"+tc.ID+"/move", a.token, map[string]any{"column_id": f.review, "after_task_id": ta.ID}),
		http.StatusUnprocessableEntity, "invalid_reference")
	expectProblem(t, e.call("POST", "/v1/tasks/"+tc.ID+"/move", a.token, map[string]any{"column_id": f.doing, "after_task_id": tc.ID}),
		http.StatusUnprocessableEntity, "invalid_reference")
}

func TestMoveRenumbersWhenGapIsTooSmall(t *testing.T) {
	f := newFixture(t)
	e, pid, a := f.e, f.board.Project.ID, f.a
	anchor := e.task(a, pid, map[string]any{"title": "Ancla", "column_id": f.review})
	tail := e.task(a, pid, map[string]any{"title": "Cola", "column_id": f.review})
	want := []string{anchor.ID}
	var inserted []string
	// Insertar siempre tras el ancla divide el hueco a la mitad: tras ~30 inserciones es < 1e-6.
	for i := 0; i < 40; i++ {
		tk := e.task(a, pid, map[string]any{"title": fmt.Sprintf("T%d", i)})
		e.move(a, tk.ID, f.review, &anchor.ID)
		inserted = append([]string{tk.ID}, inserted...)
	}
	want = append(append(want, inserted...), tail.ID)
	got := e.listTasks(a, pid, "column="+f.review)
	if !equal(ids(got), want) {
		t.Fatal("orden incorrecto tras renumerar")
	}
	for i := 1; i < len(got); i++ {
		if got[i].Position-got[i-1].Position < 1e-6 {
			t.Fatalf("posiciones sin renumerar: %v %v", got[i-1].Position, got[i].Position)
		}
	}
}

func TestVersionConflictAndPatchSemantics(t *testing.T) {
	f := newFixture(t)
	e, a := f.e, f.a
	tk := f.taskA
	rec := e.call("PATCH", "/v1/tasks/"+tk.ID, a.token, map[string]any{"title": "Nuevo título", "due_date": "2026-04-01", "estimate_hours": 3, "version": tk.Version})
	expect(t, rec, http.StatusOK)
	v2 := decodeAs[model.Task](t, rec)
	if v2.Version != tk.Version+1 || v2.Title != "Nuevo título" || *v2.DueDate != "2026-04-01" || !v2.UpdatedAt.After(tk.UpdatedAt.Add(-time.Second)) {
		t.Fatalf("patch: %+v", v2)
	}
	expectProblem(t, e.call("PATCH", "/v1/tasks/"+tk.ID, a.token, map[string]any{"title": "Otro", "version": tk.Version}), http.StatusConflict, "version_conflict")
	expectProblem(t, e.call("PATCH", "/v1/tasks/"+tk.ID, a.token, map[string]any{"title": "Otro"}), http.StatusBadRequest, "invalid_input")
	expectProblem(t, e.call("PATCH", "/v1/tasks/"+tk.ID, a.token, map[string]any{"title": nil, "version": v2.Version}), http.StatusBadRequest, "invalid_input")
	// null explícito borra; ausente no toca.
	rec = e.call("PATCH", "/v1/tasks/"+tk.ID, a.token, map[string]any{"due_date": nil, "estimate_hours": nil, "version": v2.Version})
	expect(t, rec, http.StatusOK)
	v3 := decodeAs[model.Task](t, rec)
	if v3.DueDate != nil || v3.EstimateHours != nil || v3.Title != "Nuevo título" || v3.Version != v2.Version+1 {
		t.Fatalf("null explícito: %+v", v3)
	}
	// assignee_ids / label_ids reemplazan el conjunto.
	rec = e.call("PATCH", "/v1/tasks/"+tk.ID, a.token, map[string]any{"assignee_ids": []string{a.id}, "label_ids": []string{f.label.ID}, "version": v3.Version})
	expect(t, rec, http.StatusOK)
	v4 := decodeAs[model.Task](t, rec)
	if len(v4.Assignees) != 1 || len(v4.Labels) != 1 {
		t.Fatalf("conjuntos: %+v", v4)
	}
	rec = e.call("PATCH", "/v1/tasks/"+tk.ID, a.token, map[string]any{"assignee_ids": []string{}, "version": v4.Version})
	v5 := decodeAs[model.Task](t, rec)
	if len(v5.Assignees) != 0 || len(v5.Labels) != 1 {
		t.Fatalf("reemplazo: %+v", v5)
	}
	// Borrar la etiqueta la quita de las tareas.
	expect(t, e.call("DELETE", "/v1/labels/"+f.label.ID, a.token, nil), http.StatusNoContent)
	if got := decodeAs[model.Task](t, e.call("GET", "/v1/tasks/"+tk.ID, a.token, nil)); len(got.Labels) != 0 {
		t.Fatal("etiqueta no quitada")
	}
	acts := map[string]int{}
	for _, ac := range e.repo.Activities() {
		acts[ac.Action]++
		if ac.Action == "task.updated" {
			if _, ok := ac.Data["description"]; ok {
				t.Fatal("la actividad no debe incluir contenido")
			}
		}
	}
	if acts["task.updated"] == 0 || acts["task.assigned"] != 1 || acts["task.unassigned"] != 1 {
		t.Fatalf("actividad: %v", acts)
	}
}

func TestCrossWorkspaceReferences(t *testing.T) {
	f := newFixture(t)
	e, a, pid := f.e, f.a, f.board.Project.ID
	wid2 := e.workspace(a, "Otra empresa")
	b2 := e.project(a, wid2, "OTR")
	l2 := e.label(a, b2.Project.ID, "Ajena")
	foreignCol := b2.Columns[0].ID

	bad := []map[string]any{
		{"title": "x", "label_ids": []string{l2.ID}},
		{"title": "x", "column_id": foreignCol},
		{"title": "x", "assignee_ids": []string{f.out.id}},
		{"title": "x", "assignee_ids": []string{model.NewID()}},
	}
	for _, body := range bad {
		expectProblem(t, e.call("POST", "/v1/projects/"+pid+"/tasks", a.token, body), http.StatusUnprocessableEntity, "invalid_reference")
	}
	tk := f.taskA
	expectProblem(t, e.call("PATCH", "/v1/tasks/"+tk.ID, a.token, map[string]any{"label_ids": []string{l2.ID}, "version": tk.Version}), http.StatusUnprocessableEntity, "invalid_reference")
	expectProblem(t, e.call("PATCH", "/v1/tasks/"+tk.ID, a.token, map[string]any{"column_id": foreignCol, "version": tk.Version}), http.StatusUnprocessableEntity, "invalid_reference")
	expectProblem(t, e.call("POST", "/v1/tasks/"+tk.ID+"/move", a.token, map[string]any{"column_id": foreignCol}), http.StatusUnprocessableEntity, "invalid_reference")
	expectProblem(t, e.call("PATCH", "/v1/columns/"+f.todo, a.token, map[string]any{"after_column_id": foreignCol}), http.StatusUnprocessableEntity, "invalid_reference")
	if got := decodeAs[model.Task](t, e.call("GET", "/v1/tasks/"+tk.ID, a.token, nil)); got.Version != tk.Version {
		t.Fatal("la tarea no debía cambiar")
	}
}

func TestColumnsAndLabels(t *testing.T) {
	f := newFixture(t)
	e, a, pid := f.e, f.a, f.board.Project.ID
	// Reordenar: "Hecho" primero, luego tras "Por hacer".
	expect(t, e.call("PATCH", "/v1/columns/"+f.done, a.token, map[string]any{"after_column_id": nil}), http.StatusOK)
	b := decodeAs[controller.Board](t, e.call("GET", "/v1/projects/"+pid, a.token, nil))
	if b.Columns[0].ID != f.done {
		t.Fatal("reordenar a primera")
	}
	expect(t, e.call("PATCH", "/v1/columns/"+f.done, a.token, map[string]any{"after_column_id": f.todo, "name": "Terminado"}), http.StatusOK)
	b = decodeAs[controller.Board](t, e.call("GET", "/v1/projects/"+pid, a.token, nil))
	if b.Columns[0].ID != f.todo || b.Columns[1].ID != f.done || b.Columns[1].Name != "Terminado" {
		t.Fatalf("reordenar tras: %+v", b.Columns)
	}
	// Marcar "En curso" como hecho completa sus tareas.
	moved := e.move(a, f.taskA.ID, f.doing, nil)
	expect(t, e.call("PATCH", "/v1/columns/"+f.doing, a.token, map[string]any{"is_done": true}), http.StatusOK)
	got := decodeAs[model.Task](t, e.call("GET", "/v1/tasks/"+f.taskA.ID, a.token, nil))
	if got.CompletedAt == nil || got.Version != moved.Version+1 {
		t.Fatalf("is_done de columna: %+v", got)
	}
	expectProblem(t, e.call("DELETE", "/v1/columns/"+f.doing, a.token, nil), http.StatusConflict, "column_not_empty")
	expect(t, e.call("DELETE", "/v1/columns/"+f.review, a.token, nil), http.StatusNoContent)
	// Límite de 20 columnas.
	for i := 0; i < 17; i++ {
		expect(t, e.call("POST", "/v1/projects/"+pid+"/columns", a.token, map[string]any{"name": fmt.Sprintf("C%d", i)}), http.StatusCreated)
	}
	expectProblem(t, e.call("POST", "/v1/projects/"+pid+"/columns", a.token, map[string]any{"name": "Sobra"}), http.StatusConflict, "limit_reached")
	// Última columna.
	e2 := newEnv(t)
	o := e2.login("o@example.com")
	w := e2.workspace(o, "W")
	bb := e2.project(o, w, "AB")
	for _, c := range bb.Columns[1:] {
		expect(t, e2.call("DELETE", "/v1/columns/"+c.ID, o.token, nil), http.StatusNoContent)
	}
	expectProblem(t, e2.call("DELETE", "/v1/columns/"+bb.Columns[0].ID, o.token, nil), http.StatusConflict, "last_column")
	// Etiquetas duplicadas (sin mayúsculas).
	expectProblem(t, e.call("POST", "/v1/projects/"+pid+"/labels", a.token, map[string]any{"name": "URGENTE", "color": "#FF0000"}), http.StatusConflict, "duplicate_label")
	l2 := e.label(a, pid, "Bloqueante")
	expectProblem(t, e.call("PATCH", "/v1/labels/"+l2.ID, a.token, map[string]any{"name": "urgente"}), http.StatusConflict, "duplicate_label")
	expectProblem(t, e.call("POST", "/v1/projects/"+pid+"/labels", a.token, map[string]any{"name": "Mal color", "color": "red"}), http.StatusBadRequest, "invalid_input")
}

func TestInvitations(t *testing.T) {
	f := newFixture(t)
	e, a := f.e, f.a
	m := e.login("Mario@Example.com")

	inv := e.invite(a, f.wid, "MARIO@example.com", "member")
	tok := inviteToken(t, inv)
	if inv.Email != "mario@example.com" || inv.Role != model.RoleMember || !inv.ExpiresAt.Equal(e.clock.Now().Add(7*24*time.Hour)) {
		t.Fatalf("invitación: %+v", inv)
	}
	// Email distinto → 403.
	expectProblem(t, e.call("POST", "/v1/invitations/accept", f.out.token, map[string]string{"token": tok}), http.StatusForbidden, "invitation_email_mismatch")
	// Listado sin token.
	rec := e.call("GET", "/v1/workspaces/"+f.wid+"/invitations", a.token, nil)
	expect(t, rec, http.StatusOK)
	if strings.Contains(rec.Body.String(), tok) || strings.Contains(rec.Body.String(), "token") {
		t.Fatal("el listado no debe exponer el token")
	}
	// Aceptar (sin mayúsculas).
	rec = e.call("POST", "/v1/invitations/accept", m.token, map[string]string{"token": tok})
	expect(t, rec, http.StatusOK)
	res := decodeAs[controller.AcceptResult](t, rec)
	if res.WorkspaceID != f.wid || res.Role != model.RoleMember {
		t.Fatalf("aceptar: %+v", res)
	}
	expectProblem(t, e.call("POST", "/v1/invitations/accept", m.token, map[string]string{"token": tok}), http.StatusNotFound, "invitation_not_found")
	expectProblem(t, e.call("POST", "/v1/workspaces/"+f.wid+"/invitations", a.token, map[string]string{"email": "mario@example.com", "role": "admin"}), http.StatusConflict, "already_member")
	expectProblem(t, e.call("POST", "/v1/workspaces/"+f.wid+"/invitations", a.token, map[string]string{"email": "x@example.com", "role": "owner"}), http.StatusBadRequest, "invalid_input")

	// Re-invitar revoca la anterior.
	z := e.login("zoe@example.com")
	first := inviteToken(t, e.invite(a, f.wid, "zoe@example.com", "viewer"))
	second := inviteToken(t, e.invite(a, f.wid, "zoe@example.com", "member"))
	pending := decodeAs[[]model.Invitation](t, e.call("GET", "/v1/workspaces/"+f.wid+"/invitations", a.token, nil))
	if len(pending) != 1 || pending[0].Role != model.RoleMember {
		t.Fatalf("pendientes: %+v", pending)
	}
	expectProblem(t, e.call("POST", "/v1/invitations/accept", z.token, map[string]string{"token": first}), http.StatusNotFound, "invitation_not_found")
	expect(t, e.call("POST", "/v1/invitations/accept", z.token, map[string]string{"token": second}), http.StatusOK)

	// Caducada → 404.
	e.login("yago@example.com")
	expired := inviteToken(t, e.invite(a, f.wid, "yago@example.com", "member"))
	e.clock.Advance(7*24*time.Hour + time.Minute)
	yTok := e.login("yago@example.com").token // token de acceso fresco tras avanzar el reloj
	expectProblem(t, e.call("POST", "/v1/invitations/accept", yTok, map[string]string{"token": expired}), http.StatusNotFound, "invitation_not_found")

	// Revocada → 404; revocar una invitación de otro workspace → 404.
	aTok := e.login("ana@example.com").token
	w := e.login("walter@example.com")
	inv2 := e.invite(user{token: aTok}, f.wid, "walter@example.com", "member")
	wid2 := e.workspace(user{token: aTok}, "Otro")
	expect(t, e.call("DELETE", "/v1/workspaces/"+wid2+"/invitations/"+inv2.ID, aTok, nil), http.StatusNotFound)
	expect(t, e.call("DELETE", "/v1/workspaces/"+f.wid+"/invitations/"+inv2.ID, aTok, nil), http.StatusNoContent)
	expectProblem(t, e.call("POST", "/v1/invitations/accept", w.token, map[string]string{"token": inviteToken(t, inv2)}), http.StatusNotFound, "invitation_not_found")
	expectProblem(t, e.call("POST", "/v1/invitations/accept", w.token, map[string]string{"token": "inexistente"}), http.StatusNotFound, "invitation_not_found")

	joined := 0
	for _, ac := range e.repo.Activities() {
		if ac.Action == "member.joined" {
			joined++
		}
	}
	if joined != 2 {
		t.Fatalf("member.joined: %d", joined)
	}
}

// Regresión: valores que PostgreSQL no puede almacenar (NUL en text, año 0 en date) deben dar 400,
// no 500 al llegar a la base de datos real.
func TestRejectsValuesPostgresCannotStore(t *testing.T) {
	f := newFixture(t)
	e, a, pid := f.e, f.a, f.board.Project.ID
	nul := "mal\x00nombre"

	expectProblem(t, e.call("POST", "/v1/workspaces", a.token, map[string]any{"name": nul}), http.StatusBadRequest, "invalid_input")
	expectProblem(t, e.call("POST", "/v1/projects/"+pid+"/tasks", a.token, map[string]any{"title": nul}), http.StatusBadRequest, "invalid_input")
	expectProblem(t, e.call("POST", "/v1/projects/"+pid+"/tasks", a.token, map[string]any{"title": "ok", "description": nul}), http.StatusBadRequest, "invalid_input")
	expectProblem(t, e.call("POST", "/v1/projects/"+pid+"/labels", a.token, map[string]any{"name": nul, "color": "#000000"}), http.StatusBadRequest, "invalid_input")
	expectProblem(t, e.call("GET", "/v1/projects/"+pid+"/tasks?q="+"a%00b", a.token, nil), http.StatusBadRequest, "invalid_input")
	expectProblem(t, e.call("POST", "/v1/auth/dev-login", "", map[string]any{"email": "a\x00@example.com", "name": "x"}), http.StatusBadRequest, "invalid_input")
	expectProblem(t, e.call("POST", "/v1/workspaces/"+f.wid+"/invitations", a.token, map[string]any{"email": "a\x00@example.com", "role": "member"}), http.StatusBadRequest, "invalid_input")

	// Fechas con año 0000 (no existen en PostgreSQL).
	expectProblem(t, e.call("POST", "/v1/projects/"+pid+"/tasks", a.token, map[string]any{"title": "x", "due_date": "0000-01-01"}), http.StatusBadRequest, "invalid_input")
	expectProblem(t, e.call("PATCH", "/v1/tasks/"+f.taskA.ID, a.token, map[string]any{"start_date": "0000-12-31", "version": f.taskA.Version}), http.StatusBadRequest, "invalid_input")
	// El año 1 sí es válido.
	expect(t, e.call("POST", "/v1/projects/"+pid+"/tasks", a.token, map[string]any{"title": "x", "due_date": "0001-01-01"}), http.StatusCreated)
}
