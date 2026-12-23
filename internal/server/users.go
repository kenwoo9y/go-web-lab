package server

import (
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/kenwoo9y/go-web-lab/internal/store"
)

// ---------------------------------------------------------------------------
// レスポンスの形
// ---------------------------------------------------------------------------

// userResponse は、ユーザーを返すときのJSON。API仕様の userResponseSchema に対応する。
//
// store.User をそのままJSONにせず、レスポンス用の型を別に用意している。
//   - DBの内部の値（id）を、外に出さないため。
//   - JSONのキー名（firstName）や形を、DBの都合と切り離して決めるため。
//     DBの列を足したり名前を変えたりしても、APIの形が勝手に変わらない。
//
// *string のフィールドは、nil なら null としてJSONに出る（仕様の nullable に対応）。
// time.Time は、"2026-12-24T01:02:03.456Z" のような RFC 3339 形式の文字列になる。
type userResponse struct {
	Username  string    `json:"username"`
	Email     *string   `json:"email"`
	FirstName *string   `json:"firstName"`
	LastName  *string   `json:"lastName"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// newUserResponse は、store.User をレスポンスの形に変換する。
//
// 日時は UTC にそろえて返す。
// DBから読んだ time.Time は、サーバーのタイムゾーン（ローカルなら日本時間）になっていて、
// そのままだと、動かす環境によって "+09:00" になったり "Z" になったりするため。
func newUserResponse(u store.User) userResponse {
	return userResponse{
		Username:  u.Username,
		Email:     u.Email,
		FirstName: u.FirstName,
		LastName:  u.LastName,
		CreatedAt: u.CreatedAt.UTC(),
		UpdatedAt: u.UpdatedAt.UTC(),
	}
}

// ---------------------------------------------------------------------------
// リクエストの形と入力チェック
// ---------------------------------------------------------------------------

// createUserRequest は、POST /users のボディ。
//
// username は必須なので string。ほかは省略や null ができるので *string。
// 作成のときは「キーがない」と「null」を区別する必要がない（どちらも NULL で保存）ので、
// optional ではなく、ただのポインタで受け取る。
type createUserRequest struct {
	Username  string  `json:"username"`
	Email     *string `json:"email"`
	FirstName *string `json:"firstName"`
	LastName  *string `json:"lastName"`
}

// updateUserRequest は、PATCH /users/{username} のボディ。
// 送られたキーだけを更新するので、すべて optional にしている。
type updateUserRequest struct {
	Username  optional[string]  `json:"username"`
	Email     optional[*string] `json:"email"`
	FirstName optional[*string] `json:"firstName"`
	LastName  optional[*string] `json:"lastName"`
}

// 入力の上限。DBの列の長さ（VARCHAR(n)）と同じにしている。
// DBでも長すぎる値はエラーになるが、先にここで調べると、わかりやすい400を返せる。
const (
	maxUsernameLen = 30
	maxEmailLen    = 80
	maxNameLen     = 40
)

// usernamePattern は、ユーザー名に使える文字（半角英数字、_、-）。
//
// ユーザー名はURLのパス（/users/{username}）に入るので、
// "/" や "?"、空白などが入ると、URLとして扱いにくくなる。そのため使える文字を絞っている。
//
// regexp.MustCompile は、正規表現が間違っていたら panic する。
// パッケージの変数として、プログラムの起動時に1回だけコンパイルしておくのが定番。
// （リクエストのたびにコンパイルすると遅い。正規表現は固定なので、間違っていれば起動時に気づける）
var usernamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// validateUsername は、ユーザー名が決まりに合っているかを調べる。
//
// 長さは utf8.RuneCountInString で「文字数」を数える。
// len(s) は「バイト数」なので、日本語などでは文字数と一致しない（"あ" は3バイト）。
// DBの VARCHAR(30) も文字数で数える。
// （usernamePattern で半角英数字に絞っているので、ここでは結果は同じだが、習慣として文字数で数える）
func validateUsername(s string) error {
	if s == "" {
		return errors.New("username is required")
	}
	if utf8.RuneCountInString(s) > maxUsernameLen {
		return fmt.Errorf("username must be at most %d characters", maxUsernameLen)
	}
	if !usernamePattern.MatchString(s) {
		return errors.New("username may contain only letters, digits, '_' and '-'")
	}
	return nil
}

// validateEmail は、メールアドレスを調べる。nil（null）は「メールアドレスなし」として認める。
//
// net/mail.ParseAddress は、メールアドレスを解析する標準ライブラリの関数。
// "Alice <alice@example.com>" のような名前付きの形も受け付けてしまうので、
// 解析結果のアドレス部分が、入力とまったく同じかも確かめる。
func validateEmail(p *string) error {
	if p == nil {
		return nil
	}
	if utf8.RuneCountInString(*p) > maxEmailLen {
		return fmt.Errorf("email must be at most %d characters", maxEmailLen)
	}
	addr, err := mail.ParseAddress(*p)
	if err != nil || addr.Address != *p {
		return errors.New("email must be a valid email address")
	}
	return nil
}

// validateName は、firstName / lastName を調べる。nil（null）は認める。
// 空文字は認めない。値を消したいときは、空文字ではなく null を送ってもらう
// （「値がない」の表し方を null の1つにそろえると、DBの中身も扱いやすい）。
func validateName(field string, p *string) error {
	if p == nil {
		return nil
	}
	if *p == "" {
		return fmt.Errorf("%s must not be empty (use null to clear it)", field)
	}
	if utf8.RuneCountInString(*p) > maxNameLen {
		return fmt.Errorf("%s must be at most %d characters", field, maxNameLen)
	}
	return nil
}

// validate は、作成のリクエストを調べ、最初に見つかった問題を返す。
//
// errors.Join（Go 1.20以降）で、すべての問題をまとめて返すこともできる。
// ここでは、仕様のエラーの形が {"error": "1つの文字列"} なので、最初の1つだけを返す。
func (req createUserRequest) validate() error {
	if err := validateUsername(req.Username); err != nil {
		return err
	}
	if err := validateEmail(req.Email); err != nil {
		return err
	}
	if err := validateName("firstName", req.FirstName); err != nil {
		return err
	}
	return validateName("lastName", req.LastName)
}

// validate は、更新のリクエストを調べる。送られた（Set が true の）項目だけを調べる。
func (req updateUserRequest) validate() error {
	// username は null にできない。
	// optional[string] は、null が来ると Value が "" になるので、validateUsername の
	// 「空ならエラー」で一緒に弾ける。
	if req.Username.Set {
		if err := validateUsername(req.Username.Value); err != nil {
			return err
		}
	}
	if req.Email.Set {
		if err := validateEmail(req.Email.Value); err != nil {
			return err
		}
	}
	if req.FirstName.Set {
		if err := validateName("firstName", req.FirstName.Value); err != nil {
			return err
		}
	}
	if req.LastName.Set {
		if err := validateName("lastName", req.LastName.Value); err != nil {
			return err
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// ハンドラー
// ---------------------------------------------------------------------------
//
// どのハンドラーも、だいたい次の流れになっている。
//   1. リクエストを読む（パスの値、JSONのボディ）
//   2. 入力を調べる → 問題があれば 400
//   3. store を呼ぶ → エラーなら、種類に応じて 404 / 409 / 500
//   4. 結果をレスポンスの形に変換して返す

// handleCreateUser は POST /users。ユーザーを作り、201 Created を返す。
func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var req createUserRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := req.validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	// r.Context() を渡しておくと、クライアントが接続を切ったときに、実行中のSQLもキャンセルされる。
	u, err := s.users.Create(r.Context(), store.CreateUserParams{
		Username:  req.Username,
		Email:     req.Email,
		FirstName: req.FirstName,
		LastName:  req.LastName,
	})
	if err != nil {
		s.writeStoreError(w, r, err, "user")
		return
	}

	// 201 Created では、作ったもののURLを Location ヘッダーで知らせるのがHTTPの慣習。
	// url.PathEscape は、パスに使えない文字をエスケープする（ここでは英数字だけなので変わらない）。
	w.Header().Set("Location", "/users/"+url.PathEscape(u.Username))
	writeJSON(w, http.StatusCreated, newUserResponse(u))
}

// handleGetUser は GET /users/{username}。ユーザーを1件返す。
func (s *Server) handleGetUser(w http.ResponseWriter, r *http.Request) {
	// r.PathValue は、パターンの {username} に当てはまった部分を返す（Go 1.22以降）。
	// "/users/alice" なら "alice"。%エンコードされた文字は、元に戻した値が返る。
	u, err := s.users.GetByUsername(r.Context(), r.PathValue("username"))
	if err != nil {
		s.writeStoreError(w, r, err, "user")
		return
	}
	writeJSON(w, http.StatusOK, newUserResponse(u))
}

// handleUpdateUser は PATCH /users/{username}。送られた項目だけを更新し、更新後のユーザーを返す。
//
// PUT は「まるごと置き換え」、PATCH は「一部だけ変更」に使うのがHTTPの慣習。
// PATCH なので、送られなかった項目は変更しない。
func (s *Server) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	var req updateUserRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := req.validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	// optional[T] と store.Optional[T] は、フィールドの名前と型が同じなので、
	// store.Optional[string](req.Username) のように型を変換できる。
	u, err := s.users.Update(r.Context(), r.PathValue("username"), store.UpdateUserParams{
		Username:  store.Optional[string](req.Username),
		Email:     store.Optional[*string](req.Email),
		FirstName: store.Optional[*string](req.FirstName),
		LastName:  store.Optional[*string](req.LastName),
	})
	if err != nil {
		s.writeStoreError(w, r, err, "user")
		return
	}
	writeJSON(w, http.StatusOK, newUserResponse(u))
}

// handleDeleteUser は DELETE /users/{username}。ユーザーを削除し、204 No Content を返す。
// タスクを持っているユーザーは削除できず、409 を返す（API仕様にはないが、tasks の外部キーの都合）。
func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	if err := s.users.Delete(r.Context(), r.PathValue("username")); err != nil {
		s.writeStoreError(w, r, err, "user")
		return
	}
	// 204 No Content は「成功したが、返す中身はない」という意味。ボディは書かない。
	w.WriteHeader(http.StatusNoContent)
}

// handleListUserTasks は GET /users/{username}/tasks。ユーザーのタスクを配列で返す。
func (s *Server) handleListUserTasks(w http.ResponseWriter, r *http.Request) {
	tasks, err := s.tasks.ListByUsername(r.Context(), r.PathValue("username"))
	if err != nil {
		s.writeStoreError(w, r, err, "user")
		return
	}

	// レスポンスの形に変換する。
	// 長さがわかっているので、make([]T, 0, 容量) で先に容量を確保しておくと、
	// append のたびに配列を確保し直さずに済む。長さ0で作るので、0件でもJSONは [] になる。
	res := make([]taskResponse, 0, len(tasks))
	for _, t := range tasks {
		res = append(res, newTaskResponse(t))
	}
	writeJSON(w, http.StatusOK, res)
}
