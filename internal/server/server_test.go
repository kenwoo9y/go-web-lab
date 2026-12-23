// パッケージ名を server ではなく server_test にしている（外部テストパッケージ）。
// こうすると、テストからは server パッケージの公開された名前（New など）しか使えず、
// 実際の利用者と同じ立場でテストできる（ブラックボックステスト）。
// 非公開の関数を直接テストしたいときは、package server と書く。
//
// テストファイルは、名前を _test.go で終わらせ、対象のコードと同じディレクトリに置く。
// go test ./... で実行される。go build には含まれない。
package server_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kenwoo9y/go-web-lab/internal/server"
)

// fakeDB は、テスト用の偽のDB。
// PingContext メソッドを持つので、server.Pinger インターフェースを満たす。
// err に何を入れるかで「DBが正常」「DBが落ちている」状態を作り分けられる。
type fakeDB struct{ err error }

// 使わない引数は、名前を省略して型だけを書ける（ここでは context.Context）。
func (f fakeDB) PingContext(context.Context) error { return f.err }

// テスト関数は Test で始まる名前にし、引数に *testing.T を受け取る。
//
// TestHealth は「テーブル駆動テスト」で書いている。Goで最もよく使われるテストの書き方。
// 入力と期待する結果を表（構造体のスライス）にまとめ、ループで順に確かめる。
// ケースを増やしたいときは、表に1行足すだけで済む。
func TestHealth(t *testing.T) {
	// io.Discard は、書き込まれたものをすべて捨てる Writer。
	// テストの出力がログで埋まらないように、ロガーの出力先にしている。
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// 型に名前を付けずに、その場で構造体を定義している（無名構造体）。
	// テーブル駆動テストの表では、この書き方が定番。
	tests := []struct {
		name       string
		pingErr    error
		wantStatus int
		wantBody   string
	}{
		{"db ok", nil, http.StatusOK, `{"status":"ok"}`},
		{"db down", errors.New("connection refused"), http.StatusServiceUnavailable, `{"status":"unavailable"}`},
	}
	for _, tt := range tests {
		// t.Run はサブテストを作る。
		// 結果が "TestHealth/db_ok" のようにケースごとに表示され、
		// go test -run 'TestHealth/db_down' で1つのケースだけを実行することもできる。
		//
		// Go 1.22 から、for ループの変数（tt）はループのたびに新しく作られるようになった。
		// それより前は、クロージャの中で使う前に tt := tt とコピーする必要があった。
		t.Run(tt.name, func(t *testing.T) {
			h := server.New(server.Deps{DB: fakeDB{err: tt.pingErr}, Logger: logger})

			// httptest を使うと、実際にポートを開かずにハンドラーをテストできる。
			//   - httptest.NewRequest: テスト用のリクエストを作る。
			//   - httptest.NewRecorder: http.ResponseWriter の代わりに、
			//     書き込まれたステータスコード・ヘッダー・ボディを記録する。
			// h.ServeHTTP を直接呼ぶので、高速で、ネットワークの影響も受けない。
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))

			// t.Errorf は失敗を記録して、テストを続ける。
			// t.Fatalf は失敗を記録して、そのテストをすぐに終える。
			// 以降の確認に意味がなくなる場合（前提が崩れた場合）だけ Fatal を使う。
			//
			// メッセージは "got = 実際の値, want 期待する値" の形にするのがGoの慣習。
			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			// json.Encoder は最後に改行を付けるので、TrimSpace で取り除いてから比べる。
			if got := strings.TrimSpace(rec.Body.String()); got != tt.wantBody {
				t.Errorf("body = %s, want %s", got, tt.wantBody)
			}
		})
	}
}

// TestMethodNotAllowed は、登録していないメソッドで呼ぶと 405 が返ることを確かめる。
// "GET /healthz" と登録しただけで、POST には ServeMux が自動で 405 を返す。
func TestMethodNotAllowed(t *testing.T) {
	h := server.New(server.Deps{DB: fakeDB{}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/healthz", nil))

	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
	}
}
