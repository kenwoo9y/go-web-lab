package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// タスクの状態（status 列に入れられる値）。
// マイグレーション 0002 の CHECK 制約と、同じ値にそろえる。
//
// Goには列挙型（enum）がないので、型付きの定数で代わりにすることが多い。
// ここでは、DBとJSONでそのまま文字列として使うので、string の定数にしている。
const (
	TaskStatusTodo  = "todo"
	TaskStatusDoing = "doing"
	TaskStatusDone  = "done"
)

// Task は、tasks テーブルの1行に、持ち主のユーザー名を加えたもの。
type Task struct {
	ID int64

	// PublicID は、外に見せるための識別子（UUID）。
	// pgx は UUID 型の列を、"xxxxxxxx-xxxx-..." の形の文字列として読み込めるので、string で受け取る。
	PublicID string

	Title       string
	Description *string

	// DueDate は日付だけを持つ（DATE 型）。Goには日付だけの型がないので time.Time で受け取る。
	// 時刻の部分は 00:00:00（UTC）になる。NULL を許すので *time.Time。
	DueDate *time.Time

	Status  string
	OwnerID int64

	// OwnerUsername は、持ち主（users.username）。tasks テーブルの列ではなく、users と JOIN して取り出す。
	// APIでは、内部の数値の id ではなく、ユーザー名で持ち主を表すため。
	OwnerUsername string

	CreatedAt time.Time
	UpdatedAt time.Time
}

// taskColumns は、Task を読み込むときに取り出す列。scanTask の Scan と順番を合わせる。
//
// t. と u. は、FROM 句で付けるテーブルの別名（t = tasks、u = users）。
// 2つのテーブルを JOIN すると、id や created_at のように同じ名前の列が両方にあるので、
// どちらの列かを別名で書き分ける。
const taskColumns = "t.id, t.public_id, t.title, t.description, t.due_date, t.status, t.owner_id, u.username, t.created_at, t.updated_at"

func scanTask(row rowScanner) (Task, error) {
	var t Task
	err := row.Scan(&t.ID, &t.PublicID, &t.Title, &t.Description, &t.DueDate, &t.Status, &t.OwnerID, &t.OwnerUsername, &t.CreatedAt, &t.UpdatedAt)
	return t, err
}

// TaskStore は、tasks テーブルの読み書きを担当する。
type TaskStore struct {
	db *sql.DB
}

// NewTaskStore は TaskStore を作る。
func NewTaskStore(db *sql.DB) *TaskStore {
	return &TaskStore{db: db}
}

// CreateTaskParams は、タスクを作るときに渡す値。
type CreateTaskParams struct {
	Title       string
	Description *string
	DueDate     *time.Time

	// Status が空文字なら、DBの既定値（'todo'）を使う。
	Status string

	// OwnerUsername は、持ち主のユーザー名。
	OwnerUsername string
}

// Create は、タスクを1件作り、作った行を返す。
// 持ち主のユーザーがいなければ ErrOwnerNotFound を返す。
func (s *TaskStore) Create(ctx context.Context, p CreateTaskParams) (Task, error) {
	// このSQLは、3つの工夫を組み合わせている。
	//
	// 1. INSERT ... SELECT
	//    VALUES の代わりに SELECT の結果を INSERT する。
	//    users からユーザー名で id を探し、見つかった行の id を owner_id に入れる。
	//    ユーザーがいなければ SELECT が0行なので、何も INSERT されない。
	//    「先にユーザーを探して、あとで INSERT」と2回に分けるより、SQLが1回で済む。
	//
	// 2. WITH（CTE: 共通テーブル式）
	//    WITH t AS (INSERT ... RETURNING *) と書くと、INSERT した行を
	//    t という名前の一時的なテーブルとして、あとの SELECT で使える。
	//    PostgreSQLでは、WITH の中に INSERT / UPDATE / DELETE も書ける。
	//
	// 3. JOIN
	//    t（作ったタスク）と users を owner_id でつなぎ、ユーザー名も一緒に返す。
	//    こうすると、作成・取得・更新のどれでも、同じ taskColumns と scanTask を使える。
	//
	// COALESCE(a, b) は、a が NULL なら b を返す関数。
	// NULLIF($4, '') は、$4 が空文字なら NULL を返す関数。
	// 組み合わせて「status が空文字なら 'todo'」にしている。
	//
	// プレースホルダー（$1 など）の型は、PostgreSQLが前後から推測する。
	// INSERT ... SELECT でも、入れる先の列（due_date なら DATE）から推測されるので、
	// ここでは $3::date のような型の指定（キャスト）を書かなくてよい。
	row := s.db.QueryRowContext(ctx, `
		WITH t AS (
			INSERT INTO tasks (title, description, due_date, status, owner_id)
			SELECT $1, $2, $3, COALESCE(NULLIF($4, ''), 'todo'), id
			FROM users
			WHERE username = $5
			RETURNING *
		)
		SELECT `+taskColumns+`
		FROM t
		JOIN users u ON u.id = t.owner_id`,
		p.Title, p.Description, p.DueDate, p.Status, p.OwnerUsername,
	)
	task, err := scanTask(row)

	// ユーザーが見つからず、何も INSERT されなかった場合は、0行なので sql.ErrNoRows になる。
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, ErrOwnerNotFound
	}
	if err != nil {
		return Task{}, fmt.Errorf("create task: %w", err)
	}
	return task, nil
}

// GetByPublicID は、publicID のタスクを1件取り出す。見つからなければ ErrNotFound を返す。
//
// publicID は、UUIDの形（"xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx"）であること。
// UUIDの形でない文字列を渡すと、PostgreSQLが型変換に失敗してエラーになるので、
// 呼び出し側（server）で先に形を調べておく。
func (s *TaskStore) GetByPublicID(ctx context.Context, publicID string) (Task, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT `+taskColumns+`
		FROM tasks t
		JOIN users u ON u.id = t.owner_id
		WHERE t.public_id = $1`,
		publicID,
	)
	task, err := scanTask(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, ErrNotFound
	}
	if err != nil {
		return Task{}, fmt.Errorf("get task: %w", err)
	}
	return task, nil
}

// UpdateTaskParams は、タスクを部分更新するときの値。Set が false の項目は変更しない。
//
// 持ち主（owner）は変更できないようにしている（API の決めごと）。
type UpdateTaskParams struct {
	Title       Optional[string]
	Description Optional[*string]
	DueDate     Optional[*time.Time]
	Status      Optional[string]
}

func (p UpdateTaskParams) changes() bool {
	return p.Title.Set || p.Description.Set || p.DueDate.Set || p.Status.Set
}

// Update は、publicID のタスクを部分更新し、更新後の行を返す。見つからなければ ErrNotFound を返す。
func (s *TaskStore) Update(ctx context.Context, publicID string, p UpdateTaskParams) (Task, error) {
	// 何も変更しないなら、UPDATE せずに今の値を返す（updated_at を変えないため）。
	if !p.changes() {
		return s.GetByPublicID(ctx, publicID)
	}

	// UserStore.Update と同じく、CASE 式で「変更する項目だけ新しい値にする」。
	// WITH ... UPDATE ... RETURNING で更新した行を受け取り、users と JOIN してユーザー名も返す。
	//
	// UPDATE tasks AS tasks のように別名を付けていないのは、
	// CASE の ELSE で今の値（title など）を、列名だけで参照するため。
	row := s.db.QueryRowContext(ctx, `
		WITH t AS (
			UPDATE tasks SET
				title       = CASE WHEN $2::boolean THEN $3 ELSE title       END,
				description = CASE WHEN $4::boolean THEN $5 ELSE description END,
				due_date    = CASE WHEN $6::boolean THEN $7 ELSE due_date    END,
				status      = CASE WHEN $8::boolean THEN $9 ELSE status      END
			WHERE public_id = $1
			RETURNING *
		)
		SELECT `+taskColumns+`
		FROM t
		JOIN users u ON u.id = t.owner_id`,
		publicID,
		p.Title.Set, p.Title.Value,
		p.Description.Set, p.Description.Value,
		p.DueDate.Set, p.DueDate.Value,
		p.Status.Set, p.Status.Value,
	)
	task, err := scanTask(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, ErrNotFound
	}
	if err != nil {
		return Task{}, fmt.Errorf("update task: %w", err)
	}
	return task, nil
}

// Delete は、publicID のタスクを削除する。見つからなければ ErrNotFound を返す。
func (s *TaskStore) Delete(ctx context.Context, publicID string) error {
	res, err := s.db.ExecContext(ctx, "DELETE FROM tasks WHERE public_id = $1", publicID)
	if err != nil {
		return fmt.Errorf("delete task: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete task: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ListByUsername は、username のユーザーが持つタスクを、作成順に返す。
//   - ユーザーがいなければ ErrNotFound
//   - ユーザーはいるがタスクがなければ、空のスライス（nil ではない）
func (s *TaskStore) ListByUsername(ctx context.Context, username string) ([]Task, error) {
	// まずユーザーを探す。
	// JOIN だけで1回のSQLにすると、「ユーザーがいない」と「ユーザーはいるがタスクが0件」が、
	// どちらも0行になって区別できない。
	// API仕様では前者は404、後者は200（空の配列）なので、2回に分けている。
	var ownerID int64
	err := s.db.QueryRowContext(ctx, "SELECT id FROM users WHERE username = $1", username).Scan(&ownerID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("find task owner: %w", err)
	}

	// ORDER BY を書かないと、行の順番は保証されない（実行のたびに変わることもある）。
	// created_at が同じ行もありうるので、id も並べて順番を必ず一意に決める。
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+taskColumns+`
		FROM tasks t
		JOIN users u ON u.id = t.owner_id
		WHERE t.owner_id = $1
		ORDER BY t.created_at, t.id`,
		ownerID,
	)
	if err != nil {
		return nil, fmt.Errorf("list tasks: %w", err)
	}
	defer func() { _ = rows.Close() }()

	// var tasks []Task と書くと nil スライスになり、JSONにすると null になってしまう。
	// make で長さ0のスライスを作っておけば、0件のときも [] になる。
	// API の利用者にとって、「配列のはずが null」は扱いにくいので気をつける。
	tasks := make([]Task, 0)
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, fmt.Errorf("scan task: %w", err)
		}
		// append は、スライスの末尾に要素を足した新しいスライスを返す。
		// 容量が足りなければ、裏で大きな配列を確保し直すので、必ず戻り値を代入し直す。
		tasks = append(tasks, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list tasks: %w", err)
	}
	return tasks, nil
}
