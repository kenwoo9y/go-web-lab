package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kenwoo9y/go-web-lab/internal/store"
	"github.com/kenwoo9y/go-web-lab/internal/testdb"
)

// date は、日付だけの time.Time を作る補助関数。
// DATE 型の列は、UTC の 00:00:00 として読み込まれるので、それに合わせる。
func date(y int, m time.Month, d int) time.Time {
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// taskFixture は、タスクのテストで使う store と、あらかじめ作ったユーザーをまとめたもの。
// alice と bob の2人のユーザーを作った状態で始まる。
type taskFixture struct {
	tasks *store.TaskStore
	alice store.User
	bob   store.User
}

func newTaskFixture(t *testing.T) taskFixture {
	t.Helper()
	db := testdb.New(t)
	users := store.NewUserStore(db)
	ctx := context.Background()

	alice, err := users.Create(ctx, store.CreateUserParams{Username: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	bob, err := users.Create(ctx, store.CreateUserParams{Username: "bob"})
	if err != nil {
		t.Fatal(err)
	}
	return taskFixture{tasks: store.NewTaskStore(db), alice: alice, bob: bob}
}

func TestTaskStore_CreateAndGet(t *testing.T) {
	f := newTaskFixture(t)
	ctx := context.Background()

	due := date(2026, 12, 31)
	created, err := f.tasks.Create(ctx, store.CreateTaskParams{
		Title:         "write report",
		Description:   ptr("by Friday"),
		DueDate:       &due,
		OwnerUsername: "alice",
	})
	if err != nil {
		t.Fatal(err)
	}

	// DBが決める値と、既定値が入っていること。
	if created.PublicID == "" || created.CreatedAt.IsZero() {
		t.Errorf("generated columns are empty: %+v", created)
	}
	if created.Status != store.TaskStatusTodo {
		t.Errorf("Status = %q, want todo (default)", created.Status)
	}
	// 持ち主が、ユーザー名と内部の id の両方で入っていること。
	if created.OwnerUsername != "alice" || created.OwnerID != f.alice.ID {
		t.Errorf("owner = %s (%d), want alice (%d)", created.OwnerUsername, created.OwnerID, f.alice.ID)
	}
	if created.DueDate == nil || !created.DueDate.Equal(due) {
		t.Errorf("DueDate = %v, want %v", created.DueDate, due)
	}

	got, err := f.tasks.GetByPublicID(ctx, created.PublicID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != created.ID || got.Title != "write report" || strOrNil(got.Description) != "by Friday" || got.OwnerUsername != "alice" {
		t.Errorf("GetByPublicID = %+v, want %+v", got, created)
	}
}

func TestTaskStore_CreateWithStatus(t *testing.T) {
	f := newTaskFixture(t)

	task, err := f.tasks.Create(context.Background(), store.CreateTaskParams{
		Title: "started", Status: store.TaskStatusDoing, OwnerUsername: "bob",
	})
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != store.TaskStatusDoing || task.Description != nil || task.DueDate != nil {
		t.Errorf("task = %+v", task)
	}
}

func TestTaskStore_CreateErrors(t *testing.T) {
	f := newTaskFixture(t)
	ctx := context.Background()

	// 持ち主のユーザーがいない。
	_, err := f.tasks.Create(ctx, store.CreateTaskParams{Title: "x", OwnerUsername: "nobody"})
	if !errors.Is(err, store.ErrOwnerNotFound) {
		t.Errorf("unknown owner: err = %v, want ErrOwnerNotFound", err)
	}

	// 決められた値以外の status は、DBの CHECK 制約で弾かれること。
	// （APIでは server が先に弾くので、ここに届くのはバグのときだけ）
	_, err = f.tasks.Create(ctx, store.CreateTaskParams{Title: "x", Status: "archived", OwnerUsername: "alice"})
	if err == nil {
		t.Error("invalid status: want error from CHECK constraint, got nil")
	}
}

func TestTaskStore_GetNotFound(t *testing.T) {
	f := newTaskFixture(t)

	// UUIDの形だが、存在しない publicId。
	_, err := f.tasks.GetByPublicID(context.Background(), "00000000-0000-0000-0000-000000000000")
	if !errors.Is(err, store.ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

func TestTaskStore_Update(t *testing.T) {
	f := newTaskFixture(t)
	ctx := context.Background()

	due := date(2026, 12, 31)
	created, err := f.tasks.Create(ctx, store.CreateTaskParams{
		Title: "write report", Description: ptr("draft"), DueDate: &due, OwnerUsername: "alice",
	})
	if err != nil {
		t.Fatal(err)
	}

	// status を変え、description と dueDate を NULL にする。title は送らない（変わらない）。
	updated, err := f.tasks.Update(ctx, created.PublicID, store.UpdateTaskParams{
		Description: store.Optional[*string]{Set: true, Value: nil},
		DueDate:     store.Optional[*time.Time]{Set: true, Value: nil},
		Status:      store.Optional[string]{Set: true, Value: store.TaskStatusDone},
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Title != "write report" || updated.Description != nil || updated.DueDate != nil || updated.Status != store.TaskStatusDone {
		t.Errorf("updated = %+v", updated)
	}
	if updated.OwnerUsername != "alice" {
		t.Errorf("OwnerUsername = %q, want alice", updated.OwnerUsername)
	}
	if !updated.UpdatedAt.After(created.UpdatedAt) {
		t.Errorf("UpdatedAt was not bumped: %v → %v", created.UpdatedAt, updated.UpdatedAt)
	}

	// 日付を設定し直せること。
	newDue := date(2027, 1, 15)
	updated, err = f.tasks.Update(ctx, created.PublicID, store.UpdateTaskParams{
		Title:   store.Optional[string]{Set: true, Value: "final report"},
		DueDate: store.Optional[*time.Time]{Set: true, Value: &newDue},
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Title != "final report" || updated.DueDate == nil || !updated.DueDate.Equal(newDue) {
		t.Errorf("updated = %+v", updated)
	}

	// 何も変更しないときは、updated_at も変わらないこと。
	same, err := f.tasks.Update(ctx, created.PublicID, store.UpdateTaskParams{})
	if err != nil {
		t.Fatal(err)
	}
	if !same.UpdatedAt.Equal(updated.UpdatedAt) {
		t.Errorf("UpdatedAt changed on empty update: %v → %v", updated.UpdatedAt, same.UpdatedAt)
	}

	// 存在しないタスクは ErrNotFound（変更あり・なしの両方）。
	missing := "00000000-0000-0000-0000-000000000000"
	for _, p := range []store.UpdateTaskParams{
		{Title: store.Optional[string]{Set: true, Value: "x"}},
		{},
	} {
		if _, err := f.tasks.Update(ctx, missing, p); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("update missing (%+v): err = %v, want ErrNotFound", p, err)
		}
	}
}

func TestTaskStore_Delete(t *testing.T) {
	f := newTaskFixture(t)
	ctx := context.Background()

	task, err := f.tasks.Create(ctx, store.CreateTaskParams{Title: "x", OwnerUsername: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.tasks.Delete(ctx, task.PublicID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.tasks.GetByPublicID(ctx, task.PublicID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("get deleted: err = %v, want ErrNotFound", err)
	}
	if err := f.tasks.Delete(ctx, task.PublicID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("delete again: err = %v, want ErrNotFound", err)
	}
}

func TestTaskStore_ListByUsername(t *testing.T) {
	f := newTaskFixture(t)
	ctx := context.Background()

	// タスクがまだないときは、nil ではなく空のスライスが返ること（JSONで [] にするため）。
	got, err := f.tasks.ListByUsername(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || len(got) != 0 {
		t.Errorf("empty list = %#v, want non-nil empty slice", got)
	}

	// alice に2件、bob に1件。
	for _, p := range []store.CreateTaskParams{
		{Title: "first", OwnerUsername: "alice"},
		{Title: "bob's", OwnerUsername: "bob"},
		{Title: "second", OwnerUsername: "alice"},
	} {
		if _, err := f.tasks.Create(ctx, p); err != nil {
			t.Fatal(err)
		}
	}

	got, err = f.tasks.ListByUsername(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	// 自分のタスクだけが、作成順に返ること。
	if len(got) != 2 || got[0].Title != "first" || got[1].Title != "second" {
		t.Fatalf("tasks = %+v, want [first second]", got)
	}
	for _, task := range got {
		if task.OwnerUsername != "alice" {
			t.Errorf("OwnerUsername = %q, want alice", task.OwnerUsername)
		}
	}

	if _, err := f.tasks.ListByUsername(ctx, "nobody"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown user: err = %v, want ErrNotFound", err)
	}
}
