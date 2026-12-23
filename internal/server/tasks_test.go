package server_test

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/kenwoo9y/go-web-lab/internal/store"
)

// タスクAPIのテスト。users_test.go と同じく、本物のDB（使い捨てのスキーマ）を使う。
// newTestEnv、do、decode などの補助関数は users_test.go にある。
// 同じパッケージ（server_test）のファイルどうしは、互いの関数をそのまま使える。

// taskJSON は、レスポンスを確かめるための型。null と値を区別したい項目は *string。
type taskJSON struct {
	PublicID    string  `json:"publicId"`
	Title       string  `json:"title"`
	Description *string `json:"description"`
	DueDate     *string `json:"dueDate"`
	Status      string  `json:"status"`
	OwnerID     string  `json:"ownerId"`
	CreatedAt   string  `json:"createdAt"`
	UpdatedAt   string  `json:"updatedAt"`
}

// missingID は、UUIDの形だが、どのタスクにも使われていない publicId。
const missingID = "00000000-0000-0000-0000-000000000000"

// newTaskEnv は、alice と bob の2人がいる状態のテスト環境を作る。
func newTaskEnv(t *testing.T) testEnv {
	t.Helper()
	env := newTestEnv(t)
	for _, name := range []string{"alice", "bob"} {
		if _, err := env.users.Create(context.Background(), store.CreateUserParams{Username: name}); err != nil {
			t.Fatal(err)
		}
	}
	return env
}

// createTask は、APIでタスクを作り、レスポンスを返す。作れなければテストを止める。
func createTask(t *testing.T, h http.Handler, body string) taskJSON {
	t.Helper()
	rec := do(t, h, http.MethodPost, "/tasks", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create task: status = %d, want 201; body = %s", rec.Code, rec.Body)
	}
	return decode[taskJSON](t, rec)
}

func TestCreateTask(t *testing.T) {
	h := newTaskEnv(t).h

	rec := do(t, h, http.MethodPost, "/tasks",
		`{"title":"write report","description":"by Friday","dueDate":"2026-12-31","ownerId":"alice"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body = %s", rec.Code, rec.Body)
	}
	task := decode[taskJSON](t, rec)

	if task.Title != "write report" || strOrNil(task.Description) != "by Friday" || strOrNil(task.DueDate) != "2026-12-31" {
		t.Errorf("task = %+v", task)
	}
	// status を省略すると todo。ownerId はユーザー名。
	if task.Status != "todo" || task.OwnerID != "alice" {
		t.Errorf("status = %q, ownerId = %q, want todo, alice", task.Status, task.OwnerID)
	}
	if got := rec.Header().Get("Location"); got != "/tasks/"+task.PublicID {
		t.Errorf("Location = %q, want /tasks/%s", got, task.PublicID)
	}
	if !strings.HasSuffix(task.CreatedAt, "Z") {
		t.Errorf("createdAt is not UTC: %s", task.CreatedAt)
	}

	// 省略できる項目を省くと、null で返ること。status を指定すればその値になること。
	task = createTask(t, h, `{"title":"minimal","status":"doing","ownerId":"bob"}`)
	if task.Description != nil || task.DueDate != nil || task.Status != "doing" || task.OwnerID != "bob" {
		t.Errorf("minimal task = %+v", task)
	}
}

func TestCreateTask_Errors(t *testing.T) {
	h := newTaskEnv(t).h

	tests := []struct {
		name      string
		body      string
		wantError string // 400 のエラーメッセージに含まれるべき文字列
	}{
		{"missing title", `{"ownerId":"alice"}`, "title is required"},
		{"title too long", `{"title":"` + strings.Repeat("a", 31) + `","ownerId":"alice"}`, "at most 30"},
		{"empty description", `{"title":"x","description":"","ownerId":"alice"}`, "description must not be empty"},
		{"description too long", `{"title":"x","description":"` + strings.Repeat("a", 256) + `","ownerId":"alice"}`, "at most 255"},
		{"bad date format", `{"title":"x","dueDate":"2026/12/31","ownerId":"alice"}`, "YYYY-MM-DD"},
		{"impossible date", `{"title":"x","dueDate":"2026-02-30","ownerId":"alice"}`, "YYYY-MM-DD"},
		{"invalid status", `{"title":"x","status":"archived","ownerId":"alice"}`, "status must be one of"},
		{"missing ownerId", `{"title":"x"}`, "ownerId is required"},
		{"unknown owner", `{"title":"x","ownerId":"nobody"}`, "owner not found"},
		{"unknown field", `{"title":"x","ownerId":"alice","priority":1}`, "unknown field"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(t, h, http.MethodPost, "/tasks", tt.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body = %s", rec.Code, rec.Body)
			}
			if got := decode[errorJSON](t, rec).Error; !strings.Contains(got, tt.wantError) {
				t.Errorf("error = %q, want it to contain %q", got, tt.wantError)
			}
		})
	}
}

func TestGetTask(t *testing.T) {
	h := newTaskEnv(t).h
	created := createTask(t, h, `{"title":"x","ownerId":"alice"}`)

	rec := do(t, h, http.MethodGet, "/tasks/"+created.PublicID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body)
	}
	// taskJSON には *string のフィールドがあるので、== で比べると、
	// 中身ではなくポインタ（アドレス）を比べてしまう。別々にデコードした値は、
	// 中身が同じでもアドレスが違うので、== では等しくならない。
	// reflect.DeepEqual は、ポインタの先の値までたどって比べてくれる。
	if got := decode[taskJSON](t, rec); !reflect.DeepEqual(got, created) {
		t.Errorf("task = %+v, want %+v", got, created)
	}

	// 存在しない publicId も、UUIDの形でない publicId も、404 "task not found"。
	for _, id := range []string{missingID, "not-a-uuid"} {
		rec := do(t, h, http.MethodGet, "/tasks/"+id, "")
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET /tasks/%s: status = %d, want 404", id, rec.Code)
			continue
		}
		if got := decode[errorJSON](t, rec).Error; got != "task not found" {
			t.Errorf("GET /tasks/%s: error = %q, want \"task not found\"", id, got)
		}
	}
}

func TestUpdateTask(t *testing.T) {
	h := newTaskEnv(t).h
	created := createTask(t, h, `{"title":"write report","description":"draft","dueDate":"2026-12-31","ownerId":"alice"}`)
	path := "/tasks/" + created.PublicID

	// status を変え、description と dueDate を null で消す。title は送らない（変わらない）。
	rec := do(t, h, http.MethodPatch, path, `{"status":"done","description":null,"dueDate":null}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body)
	}
	updated := decode[taskJSON](t, rec)
	if updated.Title != "write report" || updated.Status != "done" || updated.Description != nil || updated.DueDate != nil {
		t.Errorf("updated = %+v", updated)
	}
	if updated.OwnerID != "alice" || updated.PublicID != created.PublicID {
		t.Errorf("owner or publicId changed: %+v", updated)
	}

	// dueDate を設定し直す。
	rec = do(t, h, http.MethodPatch, path, `{"title":"final report","dueDate":"2027-01-15"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body)
	}
	if got := decode[taskJSON](t, rec); got.Title != "final report" || strOrNil(got.DueDate) != "2027-01-15" {
		t.Errorf("updated = %+v", got)
	}

	// 空のオブジェクトなら何も変えない（updatedAt も変わらない）。
	before := decode[taskJSON](t, do(t, h, http.MethodGet, path, ""))
	rec = do(t, h, http.MethodPatch, path, `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("empty patch: status = %d, want 200", rec.Code)
	}
	if after := decode[taskJSON](t, rec); after.UpdatedAt != before.UpdatedAt {
		t.Errorf("empty patch changed updatedAt: %s → %s", before.UpdatedAt, after.UpdatedAt)
	}
}

func TestUpdateTask_Errors(t *testing.T) {
	h := newTaskEnv(t).h
	created := createTask(t, h, `{"title":"x","ownerId":"alice"}`)
	path := "/tasks/" + created.PublicID

	tests := []struct {
		name       string
		path       string
		body       string
		wantStatus int
		wantError  string
	}{
		{"not found", "/tasks/" + missingID, `{"title":"y"}`, http.StatusNotFound, "task not found"},
		{"not a uuid", "/tasks/abc", `{"title":"y"}`, http.StatusNotFound, "task not found"},
		{"null title", path, `{"title":null}`, http.StatusBadRequest, "title is required"},
		{"null status", path, `{"status":null}`, http.StatusBadRequest, "status must be one of"},
		{"invalid status", path, `{"status":"archived"}`, http.StatusBadRequest, "status must be one of"},
		{"bad date", path, `{"dueDate":"tomorrow"}`, http.StatusBadRequest, "YYYY-MM-DD"},
		// 持ち主は変更できない決めごとなので、ownerId は知らないキーとして弾かれる。
		{"change owner", path, `{"ownerId":"bob"}`, http.StatusBadRequest, "unknown field"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(t, h, http.MethodPatch, tt.path, tt.body)
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", rec.Code, tt.wantStatus, rec.Body)
			}
			if got := decode[errorJSON](t, rec).Error; !strings.Contains(got, tt.wantError) {
				t.Errorf("error = %q, want it to contain %q", got, tt.wantError)
			}
		})
	}
}

func TestDeleteTask(t *testing.T) {
	h := newTaskEnv(t).h
	created := createTask(t, h, `{"title":"x","ownerId":"alice"}`)
	path := "/tasks/" + created.PublicID

	rec := do(t, h, http.MethodDelete, path, "")
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("status = %d, body = %q, want 204 with empty body", rec.Code, rec.Body)
	}
	for _, p := range []string{path, "/tasks/not-a-uuid"} {
		if rec := do(t, h, http.MethodDelete, p, ""); rec.Code != http.StatusNotFound {
			t.Errorf("DELETE %s: status = %d, want 404", p, rec.Code)
		}
	}

	// タスクを消したので、alice はユーザーとして削除できるようになる（409 にならない）。
	if rec := do(t, h, http.MethodDelete, "/users/alice", ""); rec.Code != http.StatusNoContent {
		t.Errorf("delete alice after her task is gone: status = %d, want 204", rec.Code)
	}
}

// TestUserTasksThroughAPI は、タスクAPIで作ったタスクが、ユーザーのタスク一覧に出ることを確かめる。
func TestUserTasksThroughAPI(t *testing.T) {
	h := newTaskEnv(t).h
	first := createTask(t, h, `{"title":"first","ownerId":"alice"}`)
	createTask(t, h, `{"title":"bob's","ownerId":"bob"}`)
	second := createTask(t, h, `{"title":"second","ownerId":"alice"}`)

	rec := do(t, h, http.MethodGet, "/users/alice/tasks", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body)
	}
	got := decode[[]taskJSON](t, rec)
	if want := []taskJSON{first, second}; !reflect.DeepEqual(got, want) {
		t.Errorf("alice's tasks = %+v, want %+v", got, want)
	}
}
