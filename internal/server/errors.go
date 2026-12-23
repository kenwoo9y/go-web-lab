package server

import (
	"errors"
	"net/http"

	"github.com/kenwoo9y/go-web-lab/internal/store"
)

// writeStoreError は、store が返したエラーを、HTTPのステータスコードとメッセージに置き換えて返す。
//
// resource は、URLで指定したものの名前（"user" や "task"）。
// ErrNotFound のときに "user not found" / "task not found" のように、何がなかったのかを伝えるのに使う。
// store の ErrNotFound は「行がない」ことしか表さないので、それが何の行なのかは、呼び出したハンドラーが知っている。
//
// errors.Is で、包まれたエラーの中まで調べて、どのセンチネルエラーかを判定する。
// どれにも当てはまらないエラー（DBにつながらない など）は、予想していない失敗なので 500 にする。
// 500 のときは、詳しい内容をログにだけ残し、クライアントには決まった文だけを返す
// （SQLやDBの情報が外に漏れないように）。
func (s *Server) writeStoreError(w http.ResponseWriter, r *http.Request, err error, resource string) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, resource+" not found")

	case errors.Is(err, store.ErrOwnerNotFound):
		// URLではなく、ボディで指定した値（ownerId）が正しくないので、404 ではなく 400。
		writeError(w, http.StatusBadRequest, err.Error())

	case errors.Is(err, store.ErrUsernameTaken),
		errors.Is(err, store.ErrEmailTaken),
		errors.Is(err, store.ErrUserHasTasks):
		// 409 Conflict は「今の状態とぶつかるので処理できない」という意味。
		// これらのエラーのメッセージは、そのままクライアントに見せてよい内容にしてある。
		writeError(w, http.StatusConflict, err.Error())

	default:
		s.logger.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
	}
}
