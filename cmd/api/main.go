// Command api は、REST APIサーバーを起動する。
//
// 使い方:
//
//	DATABASE_URL=postgres://... PORT=8080 go run ./cmd/api
//	mise run run   # mise.toml で DATABASE_URL を設定済み
//
// Ctrl+C（Dockerでは docker stop）で止めると、処理中のリクエストが終わるのを待ってから終了する。
package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/kenwoo9y/go-web-lab/internal/database"
	"github.com/kenwoo9y/go-web-lab/internal/server"
	"github.com/kenwoo9y/go-web-lab/internal/store"
)

// main と run を分けている理由は cmd/migrate/main.go のコメントを参照。
// （os.Exit は defer を実行しないので、処理の本体は error を返す run に書く）
func main() {
	// サーバーのログはJSON形式にする。
	// 1行が1つのJSONになるので、ログを集めるサービス（Cloud Logging や Datadog など）が
	// 項目ごとに読み取れ、"status が 500 のものだけ" のような検索がしやすい。
	// サーバーのログは標準出力 (os.Stdout) に出し、集めるのはコンテナの基盤に任せるのが一般的。
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(logger); err != nil {
		logger.Error("server stopped with error", "err", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	// Ctrl+C (SIGINT) か docker stop (SIGTERM) を受け取ると、ctx がキャンセルされる。
	// 下の select でそれを待ち、受け取ったら止める処理に入る。
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// --- 設定を読む ---
	// 必須の値がなければ、起動の時点でエラーにする（あとで動かなくなるより早く気づける）。
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		return errors.New("environment variable DATABASE_URL is required")
	}
	// 任意の値には既定値を用意する。
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	// --- 依存するものを作る ---
	// DBのコネクションプールは、ここで1つだけ作り、サーバー全体で使い回す。
	db, err := database.Open(ctx, dbURL)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	// --- HTTPサーバーを用意する ---
	// http.ListenAndServe(":8080", handler) という短い書き方もあるが、
	// それではタイムアウトを設定できず、止め方も選べない。
	// 本番を考えるなら、http.Server を自分で作って設定する。
	srv := &http.Server{
		// net.JoinHostPort("", "8080") は ":8080" になる。
		// ホストを空にすると、すべてのネットワークインターフェースで待ち受ける。
		// コンテナの中では、外からの通信を受けるためにこうする必要がある。
		// （"localhost:8080" にすると、コンテナの外から届かない）
		Addr: net.JoinHostPort("", port),

		// リクエストを処理するハンドラー。ルーティングは internal/server で組み立てる。
		// DB には *sql.DB を渡しているが、Deps.DB の型は Pinger インターフェース。
		// *sql.DB は PingContext メソッドを持っているので、自動的にそのインターフェースを満たす。
		// store も同じ *sql.DB（コネクションプール）を共有する。
		Handler: server.New(server.Deps{
			DB:     db,
			Users:  store.NewUserStore(db),
			Tasks:  store.NewTaskStore(db),
			Logger: logger,
		}),

		// タイムアウトの設定。既定値はどれも0（無制限）で、そのままだと危ない。
		//   - ReadHeaderTimeout: リクエストのヘッダーを読み終えるまでの時間。
		//     わざとゆっくり送って接続を占有し続ける攻撃（Slowloris）への対策。
		//     未設定だと golangci-lint の gosec (G112) が警告する。
		//   - ReadTimeout: ボディも含めて、リクエスト全体を読み終えるまでの時間。
		//   - WriteTimeout: レスポンスを書き終えるまでの時間。ハンドラーの処理時間も含まれる。
		//   - IdleTimeout: keep-alive で、次のリクエストを待つ時間。過ぎたら接続を閉じる。
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	// --- サーバーを起動する ---
	// ListenAndServe は、サーバーが止まるまで戻ってこない（ブロックする）。
	// そのまま呼ぶと、ここから先（シグナルを待つ処理）に進めない。
	// そこで go キーワードで別のゴルーチン（軽量なスレッドのようなもの）で動かし、
	// 戻ってきたエラーをチャネルで受け取る。
	//
	// チャネルのバッファを1にしているのは、ゴルーチンが送信で止まったままにならないため。
	// シグナルで止める場合、下の select はもう errCh を読まない。
	// バッファがないと、ゴルーチンは「誰かが受け取るまで」送信で待ち続けてしまう（ゴルーチンリーク）。
	errCh := make(chan error, 1)
	go func() {
		logger.Info("server started", "addr", srv.Addr)
		errCh <- srv.ListenAndServe()
	}()

	// select は、複数のチャネルのうち、先に準備できた方を実行する。
	//   - errCh: ポートが使用中などで、サーバーの起動に失敗した。
	//   - ctx.Done(): シグナルを受け取った（ctx がキャンセルされると、このチャネルが閉じる）。
	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	// --- 止める（グレースフルシャットダウン）---
	// srv.Shutdown は、次の順に止める。
	//   1. 新しい接続の受け付けをやめる。
	//   2. 処理中のリクエストが終わるのを待つ。
	//   3. すべて終わるか、shutdownCtx の期限が来たら戻る。
	// いきなり終了すると、処理中のリクエストが途中で切れてしまうので、こうする。
	// Shutdown を呼ぶと、上のゴルーチンの ListenAndServe は http.ErrServerClosed を返す。
	// これは正常に止まったという意味で、errCh に入るだけなので、ここでは扱わない。
	//
	// ctx はすでにキャンセルされているので、そのまま期限を付けて使うと、すぐ期限切れになる。
	// context.WithoutCancel でキャンセルを引き継がない ctx を作り、改めて10秒の期限を付ける。
	logger.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}
