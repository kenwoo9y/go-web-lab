// Command migrate は、まだ適用していないマイグレーションをDBに適用して終了する。
//
// 使い方:
//
//	DATABASE_URL=postgres://... go run ./cmd/migrate
//	mise run db:migrate   # mise.toml で DATABASE_URL を設定済み
//
// cmd/<名前>/main.go という置き方は、Goで実行ファイルが複数あるときの定番。
// go build ./cmd/... とすると、ディレクトリ名（api、migrate）の実行ファイルができる。
// main パッケージにはなるべく処理を書かず、internal/ の部品を組み立てるだけにする。
package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	// 自分のモジュールのパッケージは「モジュール名 + ディレクトリのパス」で読み込む。
	// モジュール名は go.mod の module 行で決まる。
	"github.com/kenwoo9y/go-web-lab/internal/database"
	"github.com/kenwoo9y/go-web-lab/internal/migrate"
	"github.com/kenwoo9y/go-web-lab/migrations"
)

// main は、ロガーを作って run を呼び、エラーなら終了コード1で終わるだけにしている。
//
// 処理の本体を、error を返す run 関数に分けるのはGoでよく使われる書き方。理由は2つある。
//   - os.Exit は、defer に登録した処理を実行せずにすぐ終了する。
//     main の中で defer db.Close() と書いて os.Exit すると、Close されない。
//     run の中なら、return したときに defer がきちんと実行される。
//   - エラーが起きたら return err と書くだけで済み、処理の流れが読みやすくなる。
func main() {
	// slog.NewTextHandler は "time=... level=INFO msg=..." のような、人が読みやすい形式で出力する。
	// 手元で実行するコマンドなので読みやすさを優先した（cmd/api はJSON形式にしている）。
	// ログは標準エラー出力 (os.Stderr) に出すのが、コマンドラインツールの慣習。
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(logger); err != nil {
		logger.Error("migration failed", "err", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	// signal.NotifyContext は、指定したシグナルを受け取るとキャンセルされる ctx を作る（Go 1.16以降）。
	//   - os.Interrupt: Ctrl+C を押したときのシグナル (SIGINT)
	//   - syscall.SIGTERM: docker stop や kill で送られる「終了してください」というシグナル
	// この ctx をDBの処理に渡しておくと、途中で止めたときに実行中のクエリもキャンセルされる。
	// stop を呼ぶと、シグナルの受け取りをやめて元の動き（すぐ終了）に戻る。
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 接続情報はコードに書かず、環境変数から受け取る（The Twelve-Factor App の考え方）。
	// 環境ごと（ローカル、Docker、本番）にコードを変えずに、接続先を切り替えられる。
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		// 決まった文章のエラーは errors.New で作る。
		// 値を埋め込んだり、別のエラーを包んだりするときは fmt.Errorf を使う。
		return errors.New("environment variable DATABASE_URL is required")
	}

	db, err := database.Open(ctx, url)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	if err := migrate.Run(ctx, db, migrations.FS, logger); err != nil {
		return err
	}
	logger.Info("migrations are up to date")
	return nil
}
