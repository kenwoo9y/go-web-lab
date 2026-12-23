// Package server は、HTTPのルーティング（どのURLをどの関数で処理するか）と、
// ハンドラー（リクエストを処理する関数）を定義する。
//
// ルーティングには、サードパーティのライブラリ（chi や gin など）を使わず、
// 標準ライブラリの net/http.ServeMux を使う。
// Go 1.22 で ServeMux が強化され、"GET /tasks/{id}" のように
// HTTPメソッドとパスの変数を書けるようになったので、多くの場合はこれで足りる。
package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/kenwoo9y/go-web-lab/internal/store"
)

// Pinger は、DBにつながるかを確かめられるもの。
//
// Goのインターフェースは「このメソッドを持っていれば、この型として扱える」という約束。
// Javaなどと違い、型の側で implements Pinger と書く必要はない。
// *sql.DB は PingContext を持っているので、何も書かなくても Pinger を満たす。
//
// ここで *sql.DB を直接受け取らずに、インターフェースにしているのはテストのため。
// テストでは、PingContext が決まったエラーを返すだけの偽物（server_test.go の fakeDB）を渡せる。
// 本物のDBを起動しなくても「DBが落ちているとき」の動きを確かめられる。
//
// インターフェースは、使う側（このパッケージ）で、必要なメソッドだけに絞って定義するのがGo流。
// 「小さなインターフェースほど使いやすい」とよく言われる（io.Reader はメソッドが1つだけ）。
type Pinger interface {
	PingContext(ctx context.Context) error
}

// Deps は、サーバーが使うもの（依存するもの）をまとめた構造体。New に渡す。
//
// 引数を New(db, users, tasks, logger) のように並べると、
// 数が増えたときに順番を間違えやすく、読んでも何を渡しているかわかりにくい。
// 構造体にすると、server.Deps{Users: ..., Logger: ...} と名前付きで書ける。
// テストで使わないもの（ヘルスチェックのテストなら Users など）は、書かなければ nil になる。
//
// Users と Tasks は、インターフェースではなく具体的な型（*store.UserStore）にしている。
// ハンドラーのテストは本物のDBで行う方針なので、偽物に差し替える必要がないため。
// 「インターフェースは、差し替える必要が出てから作る」のもGoでよく言われる考え方。
// 一方 DB は、DBなしで「DBが落ちたとき」を試したいので、Pinger インターフェースにしている。
type Deps struct {
	DB     Pinger
	Users  *store.UserStore
	Tasks  *store.TaskStore
	Logger *slog.Logger
}

// Server は、ハンドラーが使うもの（DBやロガーなど）を持つ構造体。
//
// ハンドラーをこの構造体のメソッドにすると、s.db や s.users として使える。
// グローバル変数に置くより、何に依存しているかがはっきりし、テストで差し替えやすい。
// フィールド名が小文字なので、パッケージの外からは触れない。
type Server struct {
	db     Pinger
	users  *store.UserStore
	tasks  *store.TaskStore
	logger *slog.Logger
}

// New は、ルーティングを設定した http.Handler を返す。
//
// http.Handler は ServeHTTP(w, r) メソッドだけを持つインターフェースで、
// net/http では「リクエストを処理できるもの」はすべてこの型として扱う。
// *Server を返さずに http.Handler を返しているのは、
// 呼び出し側（cmd/api）は http.Server に渡すだけで、中身を知る必要がないため。
func New(d Deps) http.Handler {
	s := &Server{db: d.DB, users: d.Users, tasks: d.Tasks, logger: d.Logger}

	// ServeMux は、リクエストのメソッドとパスを見て、登録したハンドラーに振り分ける。
	//
	// パターンの書き方（Go 1.22以降）:
	//   - "GET /healthz"   … GETのときだけ。GETを登録すると HEAD にも自動で応答する。
	//   - "/healthz"       … メソッドを書かないと、どのメソッドでも受け付ける。
	//   - "GET /tasks/{id}" … {id} の部分は、ハンドラーの中で r.PathValue("id") で取り出せる。
	//
	// パスは合っているのにメソッドが違う場合（POST /healthz など）は、
	// ServeMux が自動で 405 Method Not Allowed を返し、Allow ヘッダーも付ける。
	// どれにも合わないパスは 404 Not Found になる。
	//
	// s.handleHealth のように「レシーバー付きのメソッド」をそのまま渡せる（メソッド値）。
	// 呼ばれたときには s が束縛されているので、中で s.db を使える。
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealth)

	// ユーザーのAPI（ハンドラーは users.go）。
	// 同じパス "/users/{username}" でも、メソッドごとに別のハンドラーを登録できる。
	// "/users/{username}/tasks" は "/users/{username}" とは別のパターンとして扱われる
	// （{username} は "/" をまたがない1区切りぶんにだけ合う）。
	mux.HandleFunc("POST /users", s.handleCreateUser)
	mux.HandleFunc("GET /users/{username}", s.handleGetUser)
	mux.HandleFunc("PATCH /users/{username}", s.handleUpdateUser)
	mux.HandleFunc("DELETE /users/{username}", s.handleDeleteUser)
	mux.HandleFunc("GET /users/{username}/tasks", s.handleListUserTasks)

	// タスクのAPI（ハンドラーは tasks.go）。
	mux.HandleFunc("POST /tasks", s.handleCreateTask)
	mux.HandleFunc("GET /tasks/{publicId}", s.handleGetTask)
	mux.HandleFunc("PATCH /tasks/{publicId}", s.handleUpdateTask)
	mux.HandleFunc("DELETE /tasks/{publicId}", s.handleDeleteTask)

	// mux をミドルウェアで包んで返す。
	// すべてのリクエストは、まず logRequests を通り、その中から mux に渡される。
	return s.logRequests(mux)
}

// handleHealth は、サーバーとDBが動いているかを返す（ヘルスチェック）。
// ロードバランサーやコンテナの基盤が、定期的にこのURLを呼んで生存を確認する用途で使う。
//
// ハンドラーの引数は決まっている。
//   - w http.ResponseWriter: レスポンスを書き込む先。
//   - r *http.Request: 届いたリクエスト。r.Context() でリクエストごとの ctx が取れる。
//     クライアントが接続を切ると、この ctx はキャンセルされる。
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	// リクエストの ctx に、さらに2秒の期限を付ける。
	// DBが応答しないときに、ヘルスチェックがいつまでも返らないのを防ぐ。
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	if err := s.db.PingContext(ctx); err != nil {
		// エラーの詳しい中身はログにだけ出し、レスポンスには含めない。
		// DBのホスト名などの内部の情報を、外に見せないため。
		s.logger.Error("health check failed", "err", err)
		// 503 Service Unavailable は「今は処理できない（一時的）」という意味。
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
		// レスポンスを書いたあとは return を忘れない。
		// 忘れると、下の writeJSON も実行され、レスポンスが二重に書かれてしまう。
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// logRequests は、リクエストごとにメソッド・パス・ステータスコード・処理時間をログに出す。
//
// 「http.Handler を受け取り、http.Handler を返す関数」は、Goのミドルウェアの定番の形。
// 受け取った next の前後に処理を足して、新しいハンドラーとして返す。
// 認証やパニックからの復帰なども、同じ形で重ねていける。
//
//	handler := logRequests(recoverPanic(mux))  // 外側から順に実行される
//
// http.HandlerFunc は「普通の関数を http.Handler として扱うための型」。
// func(w, r) を http.HandlerFunc(...) に変換すると、ServeHTTP メソッドを持つようになる。
func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()

		// http.ResponseWriter には「書いたステータスコードを取り出す」方法がない。
		// そこで w を包んだ statusRecorder を next に渡し、
		// ハンドラーが WriteHeader を呼んだときに、コードを横取りして覚えておく。
		//
		// 初期値を 200 にしているのは、ハンドラーが WriteHeader を呼ばずに
		// いきなり Write した場合、net/http が自動で 200 OK を送るため。
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)

		s.logger.Info("request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration", time.Since(start),
		)
	})
}

// statusRecorder は、http.ResponseWriter を包んで、書き込まれたステータスコードを覚えておく。
//
// フィールド名を書かずに型だけを書いた http.ResponseWriter は「埋め込み」。
// 埋め込んだ型のメソッド（Header、Write、WriteHeader）は、
// statusRecorder のメソッドとしてそのまま使える（昇格する）。
// 同じ名前のメソッドを自分で定義すると、そちらが優先される。
// ここでは WriteHeader だけを上書きし、ほかはそのまま元の w に任せている。
//
// 注意: 埋め込みで昇格するのは、ResponseWriter インターフェースにあるメソッドだけ。
// 元の w が持っている http.Flusher（ストリーミング用）などは見えなくなる。
// それらが必要になったら、Unwrap() http.ResponseWriter メソッドを追加すると、
// http.NewResponseController（Go 1.20以降）が元の w までたどれるようになる。
type statusRecorder struct {
	http.ResponseWriter
	status int
}

// WriteHeader は、ステータスコードを覚えてから、元の ResponseWriter に渡す。
//
// レシーバーをポインタ (*statusRecorder) にしているのは、r.status を書き換えるため。
// 値レシーバー (statusRecorder) にすると、コピーが書き換わるだけで、
// logRequests の rec.status は 200 のままになってしまう。
func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// writeJSON は、v をJSONにして、ステータスコードとともにレスポンスとして書き込む。
//
// 引数の any は interface{} の別名（Go 1.18以降）で、どんな型の値でも受け取れる。
// json.Encoder は、構造体なら公開フィールド（大文字で始まるもの）だけをJSONにする。
func writeJSON(w http.ResponseWriter, status int, v any) {
	// 書き込む順番が大事。
	//   1. Header().Set でヘッダーを設定する
	//   2. WriteHeader でステータスコードを送る（このときヘッダーも送られる）
	//   3. ボディを書く
	// WriteHeader のあとに Header().Set しても、もう送ったあとなので反映されない。
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)

	// json.NewEncoder(w).Encode(v) は、JSONを w に直接書き込む。
	// json.Marshal で []byte を作ってから w.Write するより、メモリのコピーが少ない。
	// Encode は最後に改行を付ける（テストで strings.TrimSpace しているのはそのため）。
	//
	// エラーを捨てているのは、ステータスコードをすでに送ってしまい、
	// ここで失敗しても、クライアントに別のエラーを返す方法がないため。
	// （失敗するのは、主にクライアントが途中で接続を切ったとき）
	_ = json.NewEncoder(w).Encode(v)
}
