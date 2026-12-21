// 外部テストパッケージ（migrate_test）にして、公開された migrate.Run だけを使ってテストする。
// 詳しくは internal/server/server_test.go の先頭のコメントを参照。
package migrate_test

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/kenwoo9y/go-web-lab/internal/database"
	"github.com/kenwoo9y/go-web-lab/internal/migrate"
	"github.com/kenwoo9y/go-web-lab/migrations"
)

// TestRun は、実際のPostgreSQLを使う結合テスト。
//
// DBが必要なテストは、DBがない環境（CIや、DBを起動していない手元）では動かせない。
// そこで、環境変数 DATABASE_URL がないときは t.Skip でスキップする。
// mise run test で実行すると、mise.toml の設定で DATABASE_URL が入るので実行される。
//
// 既存のテーブルに影響しないよう、使い捨てのスキーマ（テーブルを入れる名前空間）を作り、
// その中でマイグレーションを実行して、最後にスキーマごと削除する。
func TestRun(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		// t.Skip はテストを中断し、失敗ではなく「スキップ」として扱う。
		// go test -v で見ると、SKIP と理由が表示される。
		t.Skip("DATABASE_URL is not set")
	}
	ctx := context.Background()

	// スキーマを作ったり消したりする用の接続。
	admin, err := database.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	// ここで defer admin.Close() と書いてはいけない。
	// defer は TestRun を抜けた時点で実行されるが、t.Cleanup はそのあと
	// （テスト全体が終わったとき）に実行される。defer で閉じると、
	// 下の Cleanup でスキーマを削除するときには、もう admin が閉じていて失敗してしまう。
	// 後片付けをすべて t.Cleanup に寄せると、順番を一か所で管理できる。
	//
	// t.Cleanup は、登録したのと逆の順番（後入れ先出し）で実行される。
	// 先に Close を登録しておけば、あとで登録する「スキーマの削除」のあとに閉じられる。
	t.Cleanup(func() { _ = admin.Close() })

	// 実行のたびに違う名前にして、前回の実行の残りや、同時に動くテストとぶつからないようにする。
	//
	// ここでは文字列の連結でSQLを作っている。普段は避けるべき書き方だが、
	// スキーマ名やテーブル名などの「識別子」は、$1 のようなプレースホルダーでは渡せない。
	// 名前は自分で作った値で、外から入ってくる値ではないので、SQLインジェクションの心配はない。
	schema := fmt.Sprintf("migrate_test_%d", time.Now().UnixNano())
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	// t.Cleanup は、テストが終わったときに実行する処理を登録する（Go 1.14以降）。
	// t.Fatal で途中終了した場合も実行される。
	// CASCADE は、スキーマの中にあるテーブルなども一緒に削除するという指定。
	//
	// 削除に失敗すると、DBにゴミが残り続ける。エラーは捨てずに t.Errorf で報告し、
	// 気づけるようにしておく（Cleanup の中で t.Errorf を呼ぶと、テストは失敗扱いになる）。
	t.Cleanup(func() {
		if _, err := admin.ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Errorf("drop schema %s: %v", schema, err)
		}
	})

	// 接続文字列に search_path を足して、作ったスキーマの中でテーブルを作らせる。
	// search_path は、スキーマ名を省略したときにテーブルを探す（作る）場所の設定。
	// pgx は、接続文字列のうち自分が知らない項目を、PostgreSQLの設定としてそのまま送る。
	//
	// url.Parse で分解してから組み立て直しているのは、すでに ?sslmode=disable などが
	// 付いていても、正しく & でつなげるため。文字列を直接つなぐと壊れやすい。
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()

	db, err := database.Open(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// 2回続けて実行し、2回目はエラーにならず、何もしない（冪等である）ことを確かめる。
	// 冪等とは「何回実行しても、1回実行したときと同じ結果になる」という性質。
	// for i := range 2 は、0, 1 の2回まわすループ（Go 1.22以降の、整数を range する書き方）。
	for i := range 2 {
		if err := migrate.Run(ctx, db, migrations.FS, logger); err != nil {
			t.Fatalf("run #%d: %v", i+1, err)
		}
	}

	// 記録された件数が、マイグレーションのファイル数と同じであること。
	// 2回実行しても、記録が二重になっていないことの確認にもなる。
	names, _ := fs.Glob(migrations.FS, "*.sql")
	var applied int
	// QueryRowContext は1行だけ返すクエリに使う。結果は .Scan で受け取る。
	// 行がなかった場合は、Scan が sql.ErrNoRows を返す。
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM schema_migrations").Scan(&applied); err != nil {
		t.Fatal(err)
	}
	if applied != len(names) {
		t.Errorf("applied = %d, want %d", applied, len(names))
	}

	// テーブルが、使い捨てのスキーマの中に作られていること。
	// information_schema は、DBの構造（テーブルや列の一覧）を調べられる、SQL標準のビュー。
	for _, table := range []string{"users", "tasks"} {
		var exists bool
		err := db.QueryRowContext(ctx,
			"SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema = $1 AND table_name = $2)",
			schema, table).Scan(&exists)
		if err != nil {
			t.Fatal(err)
		}
		if !exists {
			t.Errorf("table %s was not created", table)
		}
	}
}
