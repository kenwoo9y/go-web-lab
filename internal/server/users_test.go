package server_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kenwoo9y/go-web-lab/internal/server"
	"github.com/kenwoo9y/go-web-lab/internal/store"
	"github.com/kenwoo9y/go-web-lab/internal/testdb"
)

// ユーザーAPIのテストは、本物のDB（使い捨てのスキーマ）を使う。
// HTTPのリクエストから、store、SQL、DBの制約までを通して確かめられる。
// DATABASE_URL がなければ、testdb.New がテストをスキップする。

// testEnv は、1つのテストで使うものをまとめた構造体。
//   - h:     テスト対象のサーバー（http.Handler）
//   - db:    APIを通さずにテストデータを作るときに使う
//   - users: ユーザーのテストデータを作るときに使う
type testEnv struct {
	h     http.Handler
	db    *sql.DB
	users *store.UserStore
}

// newTestEnv は、使い捨てのDBにつながったテスト用のサーバーを用意する。
func newTestEnv(t *testing.T) testEnv {
	t.Helper()
	db := testdb.New(t)
	users := store.NewUserStore(db)
	h := server.New(server.Deps{
		DB:     db,
		Users:  users,
		Tasks:  store.NewTaskStore(db),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	return testEnv{h: h, db: db, users: users}
}

// addTask は、ownerID のユーザーにタスクを1件作る。
// タスクを作るAPIや store の関数はまだないので、SQLで直接作る。
func (e testEnv) addTask(t *testing.T, ownerID int64) {
	t.Helper()
	if _, err := e.db.ExecContext(context.Background(),
		"INSERT INTO tasks (title, due_date, owner_id) VALUES ('task', '2026-12-31', $1)", ownerID); err != nil {
		t.Fatal(err)
	}
}

// do は、リクエストを送ってレスポンスを返す補助関数。body が空ならボディなしで送る。
func do(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	if body != "" {
		// strings.NewReader は、文字列を io.Reader として読めるようにする。
		r = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, r)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// decode は、レスポンスのJSONを T 型に読み込む（ジェネリクスで、どの型にも使える）。
func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return v
}

// userJSON は、レスポンスを確かめるための型。
// null と値を区別したいので、nullable な項目は *string にしている。
type userJSON struct {
	Username  string  `json:"username"`
	Email     *string `json:"email"`
	FirstName *string `json:"firstName"`
	LastName  *string `json:"lastName"`
	CreatedAt string  `json:"createdAt"`
	UpdatedAt string  `json:"updatedAt"`
}

type errorJSON struct {
	Error string `json:"error"`
}

func ptr[T any](v T) *T { return &v }

func strOrNil(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

func TestCreateUser(t *testing.T) {
	h := newTestEnv(t).h

	rec := do(t, h, http.MethodPost, "/users",
		`{"username":"alice","email":"alice@example.com","firstName":"Alice","lastName":null}`)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body = %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Location"); got != "/users/alice" {
		t.Errorf("Location = %q, want /users/alice", got)
	}
	u := decode[userJSON](t, rec)
	if u.Username != "alice" || strOrNil(u.Email) != "alice@example.com" || strOrNil(u.FirstName) != "Alice" || u.LastName != nil {
		t.Errorf("user = %+v", u)
	}
	// 日時は UTC（末尾が Z）で返ること。
	if !strings.HasSuffix(u.CreatedAt, "Z") || !strings.HasSuffix(u.UpdatedAt, "Z") {
		t.Errorf("timestamps are not UTC: %s, %s", u.CreatedAt, u.UpdatedAt)
	}

	// レスポンスに id や password_hash が含まれていないこと。
	var raw map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &raw)
	for _, key := range []string{"id", "passwordHash", "password_hash"} {
		if _, ok := raw[key]; ok {
			t.Errorf("response must not contain %q", key)
		}
	}
}

func TestCreateUser_Errors(t *testing.T) {
	env := newTestEnv(t)
	h, users := env.h, env.users
	if _, err := users.Create(context.Background(), store.CreateUserParams{
		Username: "alice", Email: ptr("alice@example.com"),
	}); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name       string
		body       string
		wantStatus int
		wantError  string // エラーメッセージに含まれるべき文字列
	}{
		{"empty body", "", http.StatusBadRequest, "must not be empty"},
		{"malformed json", `{"username":`, http.StatusBadRequest, "malformed JSON"},
		{"wrong type", `{"username":123}`, http.StatusBadRequest, `"username" must be a string`},
		{"unknown field", `{"username":"bob","password":"x"}`, http.StatusBadRequest, "unknown field"},
		{"two objects", `{"username":"bob"}{"username":"carol"}`, http.StatusBadRequest, "single JSON object"},
		{"missing username", `{"email":"bob@example.com"}`, http.StatusBadRequest, "username is required"},
		{"username too long", `{"username":"` + strings.Repeat("a", 31) + `"}`, http.StatusBadRequest, "at most 30"},
		{"username with slash", `{"username":"a/b"}`, http.StatusBadRequest, "may contain only"},
		{"invalid email", `{"username":"bob","email":"not-an-email"}`, http.StatusBadRequest, "valid email"},
		{"email with display name", `{"username":"bob","email":"Bob <bob@example.com>"}`, http.StatusBadRequest, "valid email"},
		{"empty firstName", `{"username":"bob","firstName":""}`, http.StatusBadRequest, "firstName must not be empty"},
		{"duplicate username", `{"username":"alice"}`, http.StatusConflict, "username already exists"},
		{"duplicate email", `{"username":"bob","email":"alice@example.com"}`, http.StatusConflict, "email already exists"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(t, h, http.MethodPost, "/users", tt.body)
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", rec.Code, tt.wantStatus, rec.Body)
			}
			if got := decode[errorJSON](t, rec).Error; !strings.Contains(got, tt.wantError) {
				t.Errorf("error = %q, want it to contain %q", got, tt.wantError)
			}
		})
	}
}

func TestGetUser(t *testing.T) {
	env := newTestEnv(t)
	h, users := env.h, env.users
	if _, err := users.Create(context.Background(), store.CreateUserParams{Username: "alice"}); err != nil {
		t.Fatal(err)
	}

	rec := do(t, h, http.MethodGet, "/users/alice", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body)
	}
	u := decode[userJSON](t, rec)
	// 値のない項目は、キーが省略されずに null で返ること（仕様の nullable）。
	if u.Username != "alice" || u.Email != nil || u.FirstName != nil || u.LastName != nil {
		t.Errorf("user = %+v", u)
	}
	if !strings.Contains(rec.Body.String(), `"email":null`) {
		t.Errorf("body should contain \"email\":null: %s", rec.Body)
	}

	rec = do(t, h, http.MethodGet, "/users/nobody", "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown user: status = %d, want 404", rec.Code)
	}
	if got := decode[errorJSON](t, rec).Error; got != "user not found" {
		t.Errorf("error = %q, want \"user not found\"", got)
	}
}

func TestUpdateUser(t *testing.T) {
	env := newTestEnv(t)
	h, users := env.h, env.users
	if _, err := users.Create(context.Background(), store.CreateUserParams{
		Username: "alice", Email: ptr("alice@example.com"), FirstName: ptr("Alice"), LastName: ptr("Smith"),
	}); err != nil {
		t.Fatal(err)
	}

	// email を null で消し、lastName を変える。username と firstName は送らない（変わらない）。
	rec := do(t, h, http.MethodPatch, "/users/alice", `{"email":null,"lastName":"Jones"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body)
	}
	u := decode[userJSON](t, rec)
	if u.Username != "alice" || u.Email != nil || strOrNil(u.FirstName) != "Alice" || strOrNil(u.LastName) != "Jones" {
		t.Errorf("user = %+v", u)
	}

	// 空のオブジェクトなら何も変えずに、今の値を返すこと。
	rec = do(t, h, http.MethodPatch, "/users/alice", `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("empty patch: status = %d, want 200; body = %s", rec.Code, rec.Body)
	}
	if same := decode[userJSON](t, rec); same.UpdatedAt != u.UpdatedAt {
		t.Errorf("empty patch changed updatedAt: %s → %s", u.UpdatedAt, same.UpdatedAt)
	}

	// ユーザー名を変えると、新しい名前で取れるようになること。
	rec = do(t, h, http.MethodPatch, "/users/alice", `{"username":"alice2"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("rename: status = %d, want 200; body = %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, http.MethodGet, "/users/alice2", ""); rec.Code != http.StatusOK {
		t.Errorf("get renamed user: status = %d, want 200", rec.Code)
	}
}

func TestUpdateUser_Errors(t *testing.T) {
	env := newTestEnv(t)
	h, users := env.h, env.users
	ctx := context.Background()
	for _, p := range []store.CreateUserParams{
		{Username: "alice", Email: ptr("alice@example.com")},
		{Username: "bob"},
	} {
		if _, err := users.Create(ctx, p); err != nil {
			t.Fatal(err)
		}
	}

	tests := []struct {
		name       string
		path       string
		body       string
		wantStatus int
		wantError  string
	}{
		{"not found", "/users/nobody", `{"firstName":"X"}`, http.StatusNotFound, "user not found"},
		{"null username", "/users/bob", `{"username":null}`, http.StatusBadRequest, "username is required"},
		{"invalid username", "/users/bob", `{"username":"b o b"}`, http.StatusBadRequest, "may contain only"},
		{"invalid email", "/users/bob", `{"email":"x"}`, http.StatusBadRequest, "valid email"},
		{"unknown field", "/users/bob", `{"age":20}`, http.StatusBadRequest, "unknown field"},
		{"username taken", "/users/bob", `{"username":"alice"}`, http.StatusConflict, "username already exists"},
		{"email taken", "/users/bob", `{"email":"alice@example.com"}`, http.StatusConflict, "email already exists"},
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

func TestDeleteUser(t *testing.T) {
	env := newTestEnv(t)
	h, users := env.h, env.users
	ctx := context.Background()

	alice, err := users.Create(ctx, store.CreateUserParams{Username: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := users.Create(ctx, store.CreateUserParams{Username: "bob"}); err != nil {
		t.Fatal(err)
	}
	env.addTask(t, alice.ID)

	// タスクを持っている alice は 409。
	rec := do(t, h, http.MethodDelete, "/users/alice", "")
	if rec.Code != http.StatusConflict {
		t.Errorf("delete alice: status = %d, want 409; body = %s", rec.Code, rec.Body)
	}

	// bob は削除でき、204 でボディは空。
	rec = do(t, h, http.MethodDelete, "/users/bob", "")
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Errorf("delete bob: status = %d, body = %q, want 204 with empty body", rec.Code, rec.Body)
	}

	// 削除済み・存在しないユーザーは 404。
	if rec := do(t, h, http.MethodDelete, "/users/bob", ""); rec.Code != http.StatusNotFound {
		t.Errorf("delete bob again: status = %d, want 404", rec.Code)
	}
}

func TestListUserTasks(t *testing.T) {
	env := newTestEnv(t)
	h, users := env.h, env.users
	ctx := context.Background()

	alice, err := users.Create(ctx, store.CreateUserParams{Username: "alice"})
	if err != nil {
		t.Fatal(err)
	}

	// タスクがないときは、null ではなく空の配列 [] を返すこと。
	rec := do(t, h, http.MethodGet, "/users/alice/tasks", "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Errorf("empty: status = %d, body = %s, want 200 []", rec.Code, rec.Body)
	}

	env.addTask(t, alice.ID)
	rec = do(t, h, http.MethodGet, "/users/alice/tasks", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body)
	}
	tasks := decode[[]map[string]any](t, rec)
	if len(tasks) != 1 {
		t.Fatalf("tasks = %v, want 1 task", tasks)
	}
	task := tasks[0]
	// ownerId には、内部の数値の id ではなく、持ち主のユーザー名が入ること。
	if task["title"] != "task" || task["status"] != "todo" || task["dueDate"] != "2026-12-31" ||
		task["publicId"] == "" || task["ownerId"] != "alice" {
		t.Errorf("task = %v", task)
	}
	if _, ok := task["id"]; ok {
		t.Error(`task must not contain "id"`)
	}

	if rec := do(t, h, http.MethodGet, "/users/nobody/tasks", ""); rec.Code != http.StatusNotFound {
		t.Errorf("unknown user: status = %d, want 404", rec.Code)
	}
}
