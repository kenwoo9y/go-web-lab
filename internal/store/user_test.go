// store のテストは、実際のPostgreSQLを使う結合テスト。
// SQLが正しいか、制約の違反が正しいエラーに置き換わるかは、本物のDBでないと確かめられないため。
// DATABASE_URL がなければ、testdb.New がテストをスキップする。
package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/kenwoo9y/go-web-lab/internal/store"
	"github.com/kenwoo9y/go-web-lab/internal/testdb"
)

// ptr は、値のポインタを返す小さな補助関数（ジェネリクス）。
// Goでは &"alice" のように、文字列などのリテラルのアドレスを直接取れない。
// *string の項目に値を入れるときに使う。
func ptr[T any](v T) *T { return &v }

// strOrNil は、テストの失敗メッセージで *string を読みやすく表示するための補助関数。
func strOrNil(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

func TestUserStore_CreateAndGet(t *testing.T) {
	users := store.NewUserStore(testdb.New(t))
	ctx := context.Background()

	created, err := users.Create(ctx, store.CreateUserParams{
		Username:  "alice",
		Email:     ptr("alice@example.com"),
		FirstName: ptr("Alice"),
	})
	if err != nil {
		t.Fatal(err)
	}
	// DBが決める値（id、日時）が入っていること。
	if created.ID == 0 || created.CreatedAt.IsZero() || created.UpdatedAt.IsZero() {
		t.Errorf("generated columns are empty: %+v", created)
	}
	// 渡さなかった項目は NULL（nil）になること。
	if created.LastName != nil {
		t.Errorf("LastName = %q, want nil", *created.LastName)
	}

	got, err := users.GetByUsername(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != created.ID || strOrNil(got.Email) != "alice@example.com" || strOrNil(got.FirstName) != "Alice" {
		t.Errorf("GetByUsername = %+v, want %+v", got, created)
	}
}

func TestUserStore_GetNotFound(t *testing.T) {
	users := store.NewUserStore(testdb.New(t))

	_, err := users.GetByUsername(context.Background(), "nobody")
	if !errors.Is(err, store.ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

func TestUserStore_CreateConflict(t *testing.T) {
	users := store.NewUserStore(testdb.New(t))
	ctx := context.Background()

	if _, err := users.Create(ctx, store.CreateUserParams{Username: "alice", Email: ptr("a@example.com")}); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		params  store.CreateUserParams
		wantErr error
	}{
		{"same username", store.CreateUserParams{Username: "alice"}, store.ErrUsernameTaken},
		{"same email", store.CreateUserParams{Username: "bob", Email: ptr("a@example.com")}, store.ErrEmailTaken},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := users.Create(ctx, tt.params)
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("err = %v, want %v", err, tt.wantErr)
			}
		})
	}

	// email が NULL の行は、いくつあってもよい（NULL どうしは UNIQUE 制約で重複とみなされない）。
	for _, name := range []string{"no-email-1", "no-email-2"} {
		if _, err := users.Create(ctx, store.CreateUserParams{Username: name}); err != nil {
			t.Errorf("create %s: %v", name, err)
		}
	}
}

func TestUserStore_Update(t *testing.T) {
	users := store.NewUserStore(testdb.New(t))
	ctx := context.Background()

	created, err := users.Create(ctx, store.CreateUserParams{
		Username:  "alice",
		Email:     ptr("alice@example.com"),
		FirstName: ptr("Alice"),
		LastName:  ptr("Smith"),
	})
	if err != nil {
		t.Fatal(err)
	}

	// ユーザー名を変え、email を NULL にする。first_name と last_name は送らない（変えない）。
	updated, err := users.Update(ctx, "alice", store.UpdateUserParams{
		Username: store.Optional[string]{Set: true, Value: "alice2"},
		Email:    store.Optional[*string]{Set: true, Value: nil},
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Username != "alice2" {
		t.Errorf("Username = %q, want alice2", updated.Username)
	}
	if updated.Email != nil {
		t.Errorf("Email = %q, want nil", *updated.Email)
	}
	if strOrNil(updated.FirstName) != "Alice" || strOrNil(updated.LastName) != "Smith" {
		t.Errorf("unchanged fields were modified: first=%s last=%s", strOrNil(updated.FirstName), strOrNil(updated.LastName))
	}
	// トリガーで updated_at が進んでいること。created_at は変わらないこと。
	if !updated.UpdatedAt.After(created.UpdatedAt) || !updated.CreatedAt.Equal(created.CreatedAt) {
		t.Errorf("timestamps: created %v→%v, updated %v→%v", created.CreatedAt, updated.CreatedAt, created.UpdatedAt, updated.UpdatedAt)
	}

	// 古いユーザー名では、もう見つからないこと。
	if _, err := users.GetByUsername(ctx, "alice"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("old username: err = %v, want ErrNotFound", err)
	}

	// 何も変更しないときは、updated_at も変わらないこと。
	same, err := users.Update(ctx, "alice2", store.UpdateUserParams{})
	if err != nil {
		t.Fatal(err)
	}
	if !same.UpdatedAt.Equal(updated.UpdatedAt) {
		t.Errorf("UpdatedAt changed on empty update: %v → %v", updated.UpdatedAt, same.UpdatedAt)
	}
}

func TestUserStore_UpdateErrors(t *testing.T) {
	users := store.NewUserStore(testdb.New(t))
	ctx := context.Background()

	for _, p := range []store.CreateUserParams{
		{Username: "alice", Email: ptr("alice@example.com")},
		{Username: "bob", Email: ptr("bob@example.com")},
	} {
		if _, err := users.Create(ctx, p); err != nil {
			t.Fatal(err)
		}
	}

	tests := []struct {
		name     string
		username string
		params   store.UpdateUserParams
		wantErr  error
	}{
		{
			name:     "not found",
			username: "nobody",
			params:   store.UpdateUserParams{FirstName: store.Optional[*string]{Set: true, Value: ptr("X")}},
			wantErr:  store.ErrNotFound,
		},
		{
			name:     "not found without changes",
			username: "nobody",
			params:   store.UpdateUserParams{},
			wantErr:  store.ErrNotFound,
		},
		{
			name:     "username taken",
			username: "bob",
			params:   store.UpdateUserParams{Username: store.Optional[string]{Set: true, Value: "alice"}},
			wantErr:  store.ErrUsernameTaken,
		},
		{
			name:     "email taken",
			username: "bob",
			params:   store.UpdateUserParams{Email: store.Optional[*string]{Set: true, Value: ptr("alice@example.com")}},
			wantErr:  store.ErrEmailTaken,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := users.Update(ctx, tt.username, tt.params)
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("err = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestUserStore_Delete(t *testing.T) {
	db := testdb.New(t)
	users := store.NewUserStore(db)
	ctx := context.Background()

	alice, err := users.Create(ctx, store.CreateUserParams{Username: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := users.Create(ctx, store.CreateUserParams{Username: "bob"}); err != nil {
		t.Fatal(err)
	}
	// タスクを作る処理はまだ store にないので、SQLで直接作る。
	if _, err := db.ExecContext(ctx, "INSERT INTO tasks (title, owner_id) VALUES ('task', $1)", alice.ID); err != nil {
		t.Fatal(err)
	}

	// タスクを持っている alice は削除できない。
	if err := users.Delete(ctx, "alice"); !errors.Is(err, store.ErrUserHasTasks) {
		t.Errorf("delete alice: err = %v, want ErrUserHasTasks", err)
	}
	// タスクを持っていない bob は削除できる。
	if err := users.Delete(ctx, "bob"); err != nil {
		t.Errorf("delete bob: %v", err)
	}
	// 削除したあとは見つからない。もう一度削除しようとしても ErrNotFound。
	if _, err := users.GetByUsername(ctx, "bob"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("get deleted bob: err = %v, want ErrNotFound", err)
	}
	if err := users.Delete(ctx, "bob"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("delete bob again: err = %v, want ErrNotFound", err)
	}
}
