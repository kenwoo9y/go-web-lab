// Package migrate は、SQLファイルを使ってDBのスキーマ（テーブル構造）を更新する。
//
// サードパーティのツール（golang-migrate や goose など）は使わず、標準ライブラリだけで作っている。
// 仕組みは、次のとおりシンプル。
//
//  1. DBに schema_migrations テーブルを作り、適用済みのファイル名を記録する。
//  2. マイグレーションのファイルを名前順に並べ、まだ記録にないものだけを実行する。
//  3. 1ファイルを1トランザクションで実行し、成功したら記録を追加する。
//
// ルール:
//   - 適用済みのファイルは書き換えない。変更したいときは新しいファイルを追加する
//     （記録はファイル名だけなので、中身を書き換えても再実行されない）。
//   - 元に戻す処理（down）は用意していない。戻すときも、元に戻すSQLを新しいファイルで追加する。
package migrate

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"log/slog"
	"sort"
	"strings"
)

// lockKey は、PostgreSQLの advisory lock（アプリが自由に使える名前付きロック）のキー。
//
// APIサーバーを複数台同時に起動するなど、マイグレーションが同時に2回走ると、
// 同じ CREATE TABLE を2回実行してエラーになりかねない。
// 同じキーでロックを取り合うことで、同時には1つしか実行されないようにする。
// 値に意味はなく、ほかの用途とかぶらない数字であればよい。
// 数字の間の _ は、読みやすくするための区切りで、値には影響しない（Go 1.13以降）。
const lockKey int64 = 7_250_001

// Run は、fsys の直下にある *.sql のうち、まだ適用していないものをファイル名順に適用する。
// 1ファイルを1トランザクションで実行し、どれかが失敗したらそこで止まってエラーを返す。
//
// 引数を具体的な型（embed.FS）ではなく、インターフェース（fs.FS）にしているのは、
// 呼び出し側が自由に差し替えられるようにするため。
// 本番では migrations.FS（埋め込んだファイル）を、テストではメモリ上の偽のファイルなどを渡せる。
// 「引数はインターフェースで受け取り、戻り値は具体的な型で返す」は、Goでよく言われる指針。
//
// ログを出す *slog.Logger も引数で受け取っている。
// パッケージの中でグローバルなロガーを使うと、テストでログを消したり、
// 出力先を変えたりしにくくなるため（依存するものは外から渡す＝依存性の注入）。
func Run(ctx context.Context, db *sql.DB, fsys fs.FS, logger *slog.Logger) error {
	// fs.Glob は、パターンに合うファイル名の一覧を返す。
	// embed.FS では名前順に返ってくるが、それは fs.Glob の仕様として保証されたものではないので、
	// 自分で並べ替えておく。適用する順番は、マイグレーションでいちばん大事な部分。
	names, err := fs.Glob(fsys, "*.sql")
	if err != nil {
		return fmt.Errorf("list migrations: %w", err)
	}
	sort.Strings(names)

	// *sql.DB はコネクションプールなので、ExecContext を呼ぶたびに
	// 別の接続が使われるかもしれない。
	// 一方、advisory lock は「接続（セッション）」ごとに持つもので、
	// ロックを取った接続でしか解放できない。
	// そこで db.Conn でプールから1本を借り、ロックから解放まで同じ接続を使い続ける。
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("get connection: %w", err)
	}
	// conn.Close は接続を切るのではなく、プールに返す。
	// golangci-lint の errcheck は、エラーを返す関数の戻り値を無視すると警告する。
	// 単に defer conn.Close() と書くとその警告が出るので、
	// 無名関数で包み、_ = で「わざと捨てている」ことを明示している。
	defer func() { _ = conn.Close() }()

	// pg_advisory_lock は、ロックが取れるまで待つ（ブロックする）。
	// ほかのプロセスが実行中なら、それが終わるまでここで待つことになる。
	// $1 はプレースホルダー。値はSQLの文字列に埋め込まず、別に送られる。
	// 文字列を連結してSQLを作ると、SQLインジェクションの原因になるので避ける。
	if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock($1)", lockKey); err != nil {
		return fmt.Errorf("acquire lock: %w", err)
	}
	// defer は、登録したのと逆の順番（後入れ先出し）で実行される。
	// そのため、関数を抜けるときは「ロックの解放」→「接続をプールに返す」の順になる。
	// 逆の順番だと、すでに返した接続でロックを解放しようとしてしまう。
	//
	// context.WithoutCancel（Go 1.21以降）は、元の ctx の値は引き継ぐが、
	// キャンセルは引き継がない ctx を作る。
	// Ctrl+C などで ctx がキャンセルされていても、解放のSQLは実行したいので、こうしている。
	// （接続が切れればロックは自動で外れるが、プールに戻る接続にはロックが残ってしまう）
	defer func() {
		_, _ = conn.ExecContext(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock($1)", lockKey)
	}()

	// 記録用のテーブルを作る。IF NOT EXISTS なので、2回目以降は何もしない。
	// バッククォート (`) で囲んだ文字列は「生文字列リテラル」で、
	// 改行をそのまま含められ、\ によるエスケープも行われない。複数行のSQLを書くのに便利。
	if _, err := conn.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version    TEXT        PRIMARY KEY,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
		)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	applied, err := appliedVersions(ctx, conn)
	if err != nil {
		return err
	}

	for _, name := range names {
		// "0001_create_users_and_tasks.sql" → "0001_create_users_and_tasks"
		version := strings.TrimSuffix(name, ".sql")

		// map に存在しないキーを引くと、値の型のゼロ値が返る（bool なら false）。
		// そのため「キーがあるか」を別に確かめなくても、そのまま if に使える。
		if applied[version] {
			continue
		}

		body, err := fs.ReadFile(fsys, name)
		if err != nil {
			return fmt.Errorf("read %s: %w", name, err)
		}
		if err := apply(ctx, conn, version, string(body)); err != nil {
			return fmt.Errorf("apply %s: %w", name, err)
		}

		// slog は構造化ログ（Go 1.21以降の標準ライブラリ）。
		// メッセージのあとに「キー, 値, キー, 値, ...」の順で渡すと、
		// version=0001_... のように、あとで検索しやすい形で出力される。
		logger.Info("migration applied", "version", version)
	}
	return nil
}

// appliedVersions は、適用済みのバージョンを集合（set）として返す。
//
// Goには集合型がないので、map[string]bool や map[string]struct{} で代用するのが定番。
// struct{} はメモリを使わないが、bool の方が applied[v] と書くだけで判定できて読みやすい。
//
// 関数名が小文字で始まるので、このパッケージの外からは呼べない（非公開）。
// Goでは、名前の先頭が大文字か小文字かで、公開・非公開が決まる。
func appliedVersions(ctx context.Context, conn *sql.Conn) (map[string]bool, error) {
	rows, err := conn.QueryContext(ctx, "SELECT version FROM schema_migrations")
	if err != nil {
		return nil, fmt.Errorf("query schema_migrations: %w", err)
	}
	// rows は使い終わったら必ず Close する。閉じないと、接続を握ったままになる。
	defer func() { _ = rows.Close() }()

	applied := make(map[string]bool)

	// rows.Next() で1行ずつ進め、rows.Scan で列の値を変数に読み込む。
	// Scan にはポインタ（&v）を渡す。値そのものを渡すと、関数の中でコピーが書き換わるだけで、
	// 呼び出し側の v には何も入らない。
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("scan schema_migrations: %w", err)
		}
		applied[v] = true
	}

	// rows.Next() は、最後まで読んだときだけでなく、途中でエラーが起きたときも false を返す。
	// どちらだったのかは rows.Err() で確かめる。これを忘れると、途中で失敗しても気づけない。
	return applied, rows.Err()
}

// apply は、1つのマイグレーションを1トランザクションの中で実行し、
// 成功したら schema_migrations に記録する。
//
// PostgreSQLは CREATE TABLE などのスキーマ変更もトランザクションで扱える。
// そのため、ファイルの途中でエラーになっても、それまでの変更はすべて取り消され、
// 「半分だけ適用された」状態にならない。（MySQLなどはそうならないDBもある）
// 記録の INSERT も同じトランザクションに入れているので、
// 「実行したのに記録がない」「記録はあるのに実行されていない」ということも起きない。
func apply(ctx context.Context, conn *sql.Conn, version, body string) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	// トランザクションの定番の書き方。
	// 先に Rollback を defer しておき、最後まで成功したら Commit する。
	//   - 途中で return した場合: Rollback が実行され、変更が取り消される。
	//   - Commit が成功した場合: そのあとの Rollback は sql.ErrTxDone を返すだけで、何も起きない。
	// こうしておくと、どこで return しても、ロールバックし忘れることがない。
	defer func() { _ = tx.Rollback() }()

	// pgx は、引数（プレースホルダーの値）がないクエリを「シンプルクエリプロトコル」で送る。
	// このプロトコルでは、; で区切った複数の文を一度に実行できる。
	// 引数を付けると「拡張クエリプロトコル」になり、1回に1文しか実行できない。
	// マイグレーションのファイルには複数の文が入っているので、ここでは引数を付けずに実行する。
	if _, err := tx.ExecContext(ctx, body); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations (version) VALUES ($1)", version); err != nil {
		return err
	}
	return tx.Commit()
}
