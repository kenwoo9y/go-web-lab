// Package store は、DBの読み書き（SQL）を担当する。
//
// パッケージは「役割ごと」に分けている。
//   - internal/server: HTTPの受け答え（JSONの読み書き、ステータスコード、入力チェック）
//   - internal/store:  DBの読み書き（SQL）
//
// store は HTTP のことを知らない（net/http を読み込まない）。
// 逆に server は SQL のことを知らない。
// こうして関心ごとを分けておくと、SQLを変えてもハンドラーに影響せず、
// 将来 gRPC やバッチ処理から同じ store を使うこともできる。
//
// SQLはORMを使わずに手で書き、標準ライブラリの database/sql で実行する。
package store

import (
	"errors"

	// PostgreSQLが返したエラーの詳しい情報（エラーコードや制約名）を取り出すために使う。
	// database/sql には、DBごとのエラーの中身を調べる共通の仕組みがないので、
	// ここだけはドライバ (pgx) のパッケージに頼っている。
	"github.com/jackc/pgx/v5/pgconn"
)

// store が返すエラー。
//
// errors.New で作ったエラーを、パッケージの変数として公開しておく書き方を
// 「センチネルエラー」と呼ぶ（標準ライブラリの io.EOF や sql.ErrNoRows と同じ形）。
// 呼び出し側は errors.Is(err, store.ErrNotFound) で、どのエラーかを判定できる。
//
// こうしておくと、server は「PostgreSQLのエラーコード 23505」のような
// DB固有の事情を知らずに、「ユーザー名が使われている → 409」と判断できる。
var (
	// ErrNotFound は、対象の行が見つからなかったことを表す。
	ErrNotFound = errors.New("not found")

	// ErrUsernameTaken は、そのユーザー名がすでに使われていることを表す。
	ErrUsernameTaken = errors.New("username already exists")

	// ErrEmailTaken は、そのメールアドレスがすでに使われていることを表す。
	ErrEmailTaken = errors.New("email already exists")

	// ErrUserHasTasks は、タスクを持っているためユーザーを削除できないことを表す。
	// tasks.owner_id の外部キーが ON DELETE RESTRICT になっているため起きる。
	ErrUserHasTasks = errors.New("user has tasks")

	// ErrOwnerNotFound は、タスクの持ち主として指定したユーザーがいないことを表す。
	// ErrNotFound と分けているのは、HTTPでの意味が違うため。
	// ErrNotFound は「URLで指定したもの（/tasks/{publicId}）がない」ので 404、
	// こちらは「リクエストのボディの値（ownerId）が正しくない」ので 400 にする。
	ErrOwnerNotFound = errors.New("owner not found")
)

// PostgreSQLのエラーコード（SQLSTATE）。5文字の決まったコードで、意味は公式ドキュメントにまとまっている。
// https://www.postgresql.org/docs/current/errcodes-appendix.html
const (
	codeUniqueViolation = "23505" // UNIQUE 制約に違反した

	// 参照されている行を削除しようとしたときのコードは、外部キーの設定で変わる。
	//   - ON DELETE RESTRICT  → 23001 (restrict_violation)
	//   - ON DELETE NO ACTION → 23503 (foreign_key_violation)  ※何も書かないときの既定
	// tasks.owner_id は RESTRICT なので 23001 になる。
	// 将来 NO ACTION に変えても動くよう、両方を扱う。
	codeRestrictViolation   = "23001"
	codeForeignKeyViolation = "23503"
)

// pgError は、err の中に PostgreSQLのエラー (*pgconn.PgError) があれば、それを返す。
//
// errors.As は、包まれたエラーをたどっていき、指定した型のエラーが見つかったら
// 2つ目の引数（ポインタ）に入れて true を返す。
// errors.Is が「この値と同じエラーか」を調べるのに対し、
// errors.As は「この型のエラーか」を調べて、中身（フィールド）を取り出すのに使う。
func pgError(err error) (*pgconn.PgError, bool) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr, true
	}
	return nil, false
}

// rowScanner は、*sql.Row と *sql.Rows のどちらでも受け取るためのインターフェース。
//
// 1行だけ取る QueryRowContext は *sql.Row を、複数行を取る QueryContext は *sql.Rows を返す。
// どちらも Scan(dest ...any) error を持っているので、このインターフェースで受け取れば、
// 「行を構造体に読み込む処理」を1つの関数にまとめられる（scanUser、scanTask）。
type rowScanner interface {
	Scan(dest ...any) error
}

// Optional は、PATCH のような部分更新で「その項目を変更するか」と「新しい値」を組にしたもの。
//
// 部分更新では、次の3つを区別する必要がある。
//   - 項目を送らなかった        → 変更しない           （Set: false）
//   - 値を送った ("a@b.com")    → その値にする         （Set: true, Value: 値）
//   - null を送った             → NULL にする（消す）  （Set: true, Value: nil）
//
// ポインタ (*string) だけでは「送らなかった」と「null を送った」の両方が nil になり、区別できない。
// そこで、変更するかどうかを Set で別に持つ。
//
// [T any] は型パラメーター（ジェネリクス、Go 1.18以降）。
// Optional[string] や Optional[*string] のように、中身の型を使う側で決められる。
type Optional[T any] struct {
	Set   bool
	Value T
}
