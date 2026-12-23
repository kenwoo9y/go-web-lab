package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// maxBodyBytes は、受け付けるリクエストボディの最大サイズ（1MiB）。
// 1 << 20 は「1を20ビット左にずらす」で、2の20乗 = 1,048,576。
// 上限を付けないと、巨大なボディを送りつけられてメモリを使い切る攻撃に弱くなる。
const maxBodyBytes = 1 << 20

// errorResponse は、エラーのときに返すJSON。API仕様の errorResponseSchema に対応する。
//
// 構造体のフィールドの後ろの `json:"error"` は「構造体タグ」。
// encoding/json は、このタグを見てJSONのキー名を決める。
// タグがないと、フィールド名そのまま（"Error"）がキーになる。
type errorResponse struct {
	Error string `json:"error"`
}

// writeError は、{"error": "メッセージ"} の形でエラーを返す。
func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, errorResponse{Error: message})
}

// decodeJSON は、リクエストボディのJSONを dst に読み込む。
// 問題があれば、クライアントに見せてよいメッセージのエラーを返す（ハンドラーはそのまま400で返す）。
//
// json.NewDecoder(r.Body).Decode(dst) だけでも読めるが、それだと次のことが起きる。
//   - 知らないキー（"usrname" のようなタイプミス）が、エラーにならず黙って無視される。
//   - {"a":1}{"b":2} のように、JSONの後ろに余分なデータがあっても気づかない。
//   - ボディの大きさに上限がない。
//
// dst の型を any にしているので、どんな構造体のポインタでも受け取れる。
// 中身を書き換えてもらうため、呼び出し側は必ずポインタ（&req）を渡す。
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	// http.MaxBytesReader は、上限を超えて読もうとするとエラーを返す Reader を作る。
	// w も渡すのは、上限を超えたときに、この接続を閉じるようサーバーに伝えるため。
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)

	dec := json.NewDecoder(r.Body)
	// 構造体にないキーが来たら、エラーにする。
	dec.DisallowUnknownFields()

	if err := dec.Decode(dst); err != nil {
		// errors.As で、エラーの「種類」ごとに、わかりやすいメッセージに直す。
		var syntaxErr *json.SyntaxError
		var typeErr *json.UnmarshalTypeError
		var maxErr *http.MaxBytesError
		switch {
		case errors.Is(err, io.EOF):
			// ボディが空だった。
			return errors.New("request body must not be empty")
		case errors.As(err, &syntaxErr), errors.Is(err, io.ErrUnexpectedEOF):
			return errors.New("request body contains malformed JSON")
		case errors.As(err, &typeErr):
			// 例: "username": 123 のように、文字列のところに数値が来た。
			return fmt.Errorf("field %q must be a %s", typeErr.Field, typeErr.Type)
		case errors.As(err, &maxErr):
			return fmt.Errorf("request body must not be larger than %d bytes", maxBodyBytes)
		default:
			// DisallowUnknownFields による "json: unknown field \"xxx\"" など。
			return err
		}
	}

	// 1つ目のJSONを読んだあとに、まだデータが残っていないかを確かめる。
	// もう一度 Decode して io.EOF（終わり）なら、余分なデータはない。
	// 空の構造体へのポインタ &struct{}{} は、「読み捨て用の入れ物」としてよく使われる。
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("request body must contain a single JSON object")
	}
	return nil
}

// optional は、JSONで「キーが送られたか」を覚えておくための型。PATCH のリクエストで使う。
//
// 部分更新では、次の3つを区別したい（詳しくは store.Optional のコメント）。
//   - キーがない       {}                 → 変更しない
//   - 値がある         {"email": "a@b"}   → その値にする
//   - null             {"email": null}    → NULL にする
//
// encoding/json は、キーがないときは何もしない（フィールドはゼロ値のまま）。
// キーがあれば、値が null でも、この型の UnmarshalJSON を呼ぶ。
// そこで UnmarshalJSON の中で Set = true にしておけば、「キーが送られた」ことがわかる。
//
// フィールドの名前と型を store.Optional と同じにしてある（Set bool と Value T）。
// 中身の形が同じ型どうしは、store.Optional[*string](o) のように型を変換できる。
// JSONの都合（UnmarshalJSON）は HTTP の層にだけ置き、store には持ち込まないための工夫。
type optional[T any] struct {
	Set   bool
	Value T
}

// UnmarshalJSON は、json.Unmarshaler インターフェースを実装する。
// encoding/json は、このメソッドを持つ型に出会うと、自分で読む代わりにこのメソッドを呼ぶ。
//
// レシーバーをポインタ (*optional[T]) にしているのは、o.Set と o.Value を書き換えるため。
func (o *optional[T]) UnmarshalJSON(data []byte) error {
	o.Set = true
	// T が *string のとき、data が null なら Value は nil になる。
	// T が string のとき、data が null なら Value は "" のまま（エラーにはならない）。
	return json.Unmarshal(data, &o.Value)
}
