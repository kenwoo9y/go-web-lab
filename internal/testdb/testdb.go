// Package testdb は、テストで使う使い捨てのDBを用意する。
//
// テストのたびに新しいスキーマ（テーブルを入れる名前空間）を作り、マイグレーションを流して渡す。
// テストが終わったらスキーマごと削除する。
// テストどうしでデータが混ざらず、開発用のテーブル（public スキーマ）にも触れない。
//
// テスト用のパッケージだが、ファイル名を _test.go にはしていない。
// _test.go のファイルは、そのパッケージのテストからしか使えないため。
// ほかのパッケージ（store や server）のテストから使えるよう、普通のパッケージにしている。
// internal/ の下にあるので、このモジュールの外からは使えない。
package testdb

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/kenwoo9y/go-web-lab/internal/database"
	"github.com/kenwoo9y/go-web-lab/internal/migrate"
	"github.com/kenwoo9y/go-web-lab/migrations"
)

// New は、マイグレーション済みの使い捨てスキーマにつながる *sql.DB を返す。
//
// 環境変数 DATABASE_URL がなければ、呼び出したテストをスキップする。
// 後片付け（スキーマの削除と接続を閉じること）は t.Cleanup に登録するので、呼び出し側は何もしなくてよい。
//
// 引数に testing.TB を受け取っている。これは *testing.T（テスト）と *testing.B（ベンチマーク）の
// 両方が満たすインターフェースなので、どちらからでも呼べる。
func New(tb testing.TB) *sql.DB {
	// t.Helper を呼んでおくと、この関数の中で t.Fatal したとき、
	// エラーの行番号が「この関数の中」ではなく「呼び出したテストの行」で表示される。
	// テスト用の補助関数では、最初に呼ぶのが定番。
	tb.Helper()

	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		tb.Skip("DATABASE_URL is not set")
	}
	ctx := context.Background()

	admin, err := database.Open(ctx, dsn)
	if err != nil {
		tb.Fatal(err)
	}
	// t.Cleanup は、登録したのと逆の順番で実行される。
	// admin の Close を最初に登録しておくと、スキーマの削除などのあと、最後に実行される。
	tb.Cleanup(func() { _ = admin.Close() })

	// 識別子（スキーマ名）はプレースホルダーで渡せないので、文字列で組み立てる。
	// 自分で作った名前なので、SQLインジェクションの心配はない。
	schema := fmt.Sprintf("test_%d", time.Now().UnixNano())
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		if _, err := admin.ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			tb.Errorf("drop schema %s: %v", schema, err)
		}
	})

	// 接続文字列に search_path を足し、作ったスキーマにテーブルを作る（探す）ようにする。
	u, err := url.Parse(dsn)
	if err != nil {
		tb.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()

	db, err := database.Open(ctx, u.String())
	if err != nil {
		tb.Fatal(err)
	}
	// スキーマを削除する前に、こちらの接続を閉じておく（登録が後なので、先に実行される）。
	tb.Cleanup(func() { _ = db.Close() })

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := migrate.Run(ctx, db, migrations.FS, logger); err != nil {
		tb.Fatal(err)
	}
	return db
}
