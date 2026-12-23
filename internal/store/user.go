package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// User は、users テーブルの1行を表す。
//
// NULL を許す列は *string（ポインタ）にしている。NULL のときは nil になる。
// database/sql には sql.NullString という型もあるが、次の理由でポインタの方が扱いやすいことが多い。
//   - JSON にするとき、*string なら nil が自動で null になる
//   - 使う側で .Valid と .String を確かめる手間がない
//
// password_hash はまだ使わないので、構造体にもSQLにも含めていない。
// 「必要になるまで取り出さない」ことで、誤ってレスポンスに載せてしまう事故も防げる。
type User struct {
	ID        int64
	Username  string
	Email     *string
	FirstName *string
	LastName  *string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// userColumns は、User を読み込むときに SELECT / RETURNING で取り出す列。
// scanUser の Scan に渡す順番と、必ず一致させる。
// SELECT * と書かないのは、テーブルに列が増えたときに順番がずれて壊れるのを防ぐため。
const userColumns = "id, username, email, first_name, last_name, created_at, updated_at"

// scanUser は、userColumns の順に並んだ1行を User に読み込む。
//
// Scan には、読み込み先のポインタを渡す。
// u.Email は *string なので、&u.Email は **string（ポインタのポインタ）になる。
// database/sql は、列が NULL なら u.Email を nil に、値があれば新しい文字列を指すようにする。
func scanUser(row rowScanner) (User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Username, &u.Email, &u.FirstName, &u.LastName, &u.CreatedAt, &u.UpdatedAt)
	return u, err
}

// UserStore は、users テーブルの読み書きを担当する。
//
// 中に持っているのは *sql.DB（コネクションプール）だけ。
// 複数のゴルーチン（＝同時に来た複数のリクエスト）から使っても安全。
type UserStore struct {
	db *sql.DB
}

// NewUserStore は UserStore を作る。
//
// Goにはコンストラクタという仕組みはないので、New〇〇 という名前の関数で作るのが慣習。
func NewUserStore(db *sql.DB) *UserStore {
	return &UserStore{db: db}
}

// CreateUserParams は、ユーザーを作るときに渡す値。
//
// 引数が増えてきたら、関数の引数を並べるより、構造体にまとめる方が読みやすい。
// 呼び出し側で CreateUserParams{Username: "alice"} のように、名前付きで書けるため。
type CreateUserParams struct {
	Username  string
	Email     *string
	FirstName *string
	LastName  *string
}

// Create は、ユーザーを1件作り、作った行を返す。
// ユーザー名かメールアドレスが使われていたら、ErrUsernameTaken か ErrEmailTaken を返す。
func (s *UserStore) Create(ctx context.Context, p CreateUserParams) (User, error) {
	// RETURNING を付けると、INSERT した行（DBが決めた id や created_at も含む）をそのまま受け取れる。
	// INSERT のあとに改めて SELECT しなくて済む（PostgreSQLの機能）。
	//
	// p.Email などが nil のときは、NULL として保存される。
	// database/sql は、nil のポインタを NULL に、値があるポインタを中身の値に変換して送る。
	row := s.db.QueryRowContext(ctx, `
		INSERT INTO users (username, email, first_name, last_name)
		VALUES ($1, $2, $3, $4)
		RETURNING `+userColumns,
		p.Username, p.Email, p.FirstName, p.LastName,
	)
	u, err := scanUser(row)
	if err != nil {
		return User{}, userWriteError(err)
	}
	return u, nil
}

// GetByUsername は、ユーザー名でユーザーを1件取り出す。見つからなければ ErrNotFound を返す。
func (s *UserStore) GetByUsername(ctx context.Context, username string) (User, error) {
	row := s.db.QueryRowContext(ctx,
		"SELECT "+userColumns+" FROM users WHERE username = $1",
		username,
	)
	u, err := scanUser(row)

	// QueryRowContext は、行が見つからなくてもその場ではエラーを返さない。
	// Scan を呼んだときに、はじめて sql.ErrNoRows が返る。
	// sql.ErrNoRows はSQLの事情なので、そのまま上に返さず、store のエラーに置き換える。
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("get user: %w", err)
	}
	return u, nil
}

// UpdateUserParams は、ユーザーを部分更新するときの値。
// Set が false の項目は変更しない。
//
//   - Username は NOT NULL の列なので、Optional[string]（null にはできない）。
//   - ほかは NULL を許す列なので、Optional[*string]。Value が nil なら NULL にする。
type UpdateUserParams struct {
	Username  Optional[string]
	Email     Optional[*string]
	FirstName Optional[*string]
	LastName  Optional[*string]
}

// changes は、変更する項目が1つでもあるかを返す。
func (p UpdateUserParams) changes() bool {
	return p.Username.Set || p.Email.Set || p.FirstName.Set || p.LastName.Set
}

// Update は、username のユーザーを部分更新し、更新後の行を返す。
//   - ユーザーがいなければ ErrNotFound
//   - 新しいユーザー名やメールアドレスが使われていれば ErrUsernameTaken / ErrEmailTaken
func (s *UserStore) Update(ctx context.Context, username string, p UpdateUserParams) (User, error) {
	// 何も変更しないなら、UPDATE せずに今の値を返す。
	// UPDATE すると、値が同じでもトリガーで updated_at が更新されてしまうため。
	if !p.changes() {
		return s.GetByUsername(ctx, username)
	}

	// 部分更新のSQLは、変更する列だけを SET に並べるよう、文字列を組み立てる方法もある。
	// ここでは、SQLを1つに固定したまま、CASE 式で列ごとに切り替えている。
	//
	//   email = CASE WHEN $4 THEN $5 ELSE email END
	//     → $4 が true なら新しい値 $5 に、false なら今の値 (email) のまま
	//
	// SQLが固定なので、読みやすく、組み立て間違いによる不具合や SQLインジェクションの心配もない。
	// $2::boolean の :: は型変換（キャスト）。true / false を渡すことをPostgreSQLに明示している。
	row := s.db.QueryRowContext(ctx, `
		UPDATE users SET
			username   = CASE WHEN $2::boolean THEN $3 ELSE username   END,
			email      = CASE WHEN $4::boolean THEN $5 ELSE email      END,
			first_name = CASE WHEN $6::boolean THEN $7 ELSE first_name END,
			last_name  = CASE WHEN $8::boolean THEN $9 ELSE last_name  END
		WHERE username = $1
		RETURNING `+userColumns,
		username,
		p.Username.Set, p.Username.Value,
		p.Email.Set, p.Email.Value,
		p.FirstName.Set, p.FirstName.Value,
		p.LastName.Set, p.LastName.Value,
	)
	u, err := scanUser(row)

	// WHERE に合う行がなければ、RETURNING も0行なので sql.ErrNoRows になる。
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, userWriteError(err)
	}
	return u, nil
}

// Delete は、username のユーザーを削除する。
//   - ユーザーがいなければ ErrNotFound
//   - タスクを持っていれば ErrUserHasTasks（外部キーの ON DELETE RESTRICT による）
func (s *UserStore) Delete(ctx context.Context, username string) error {
	// 行を返さないSQLには ExecContext を使う。
	// 戻り値の sql.Result から、影響した行数 (RowsAffected) が取れる。
	res, err := s.db.ExecContext(ctx, "DELETE FROM users WHERE username = $1", username)
	if err != nil {
		// 「先に SELECT でタスクがあるか調べてから DELETE する」と書くと、
		// 調べたあと、削除する前に、別のリクエストがタスクを追加するかもしれない（競合状態）。
		// DBの制約に判定を任せ、違反したらエラーを置き換える方が、確実でSQLも1回で済む。
		if pgErr, ok := pgError(err); ok &&
			(pgErr.Code == codeRestrictViolation || pgErr.Code == codeForeignKeyViolation) &&
			pgErr.ConstraintName == "tasks_owner_id_fkey" {
			return ErrUserHasTasks
		}
		return fmt.Errorf("delete user: %w", err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete user: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// userWriteError は、INSERT / UPDATE で起きたエラーを、store のエラーに置き換える。
//
// UNIQUE 制約に違反した場合、どの制約に違反したかは PgError.ConstraintName でわかる。
// 制約名はマイグレーションで自分で付けた名前（users_username_key など）。
// 名前を付けておいたので、ここで確実に見分けられる。
func userWriteError(err error) error {
	if pgErr, ok := pgError(err); ok && pgErr.Code == codeUniqueViolation {
		switch pgErr.ConstraintName {
		case "users_username_key":
			return ErrUsernameTaken
		case "users_email_key":
			return ErrEmailTaken
		}
	}
	return fmt.Errorf("write user: %w", err)
}
