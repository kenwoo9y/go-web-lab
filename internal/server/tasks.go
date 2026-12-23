package server

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/kenwoo9y/go-web-lab/internal/store"
)

// ---------------------------------------------------------------------------
// レスポンスの形
// ---------------------------------------------------------------------------

// taskResponse は、タスクを返すときのJSON。API仕様の taskResponseSchema に対応する。
//
//   - 外に見せる識別子は publicId（UUID）。内部の連番の id は出さない。
//   - ownerId は、持ち主のユーザー名。内部の users.id（数値）は出さない。
//     User API でもユーザーはユーザー名で表しているので、それにそろえている。
//   - dueDate は日付だけなので、"2026-12-31" の形の文字列（ない場合は null）。
type taskResponse struct {
	PublicID    string    `json:"publicId"`
	Title       string    `json:"title"`
	Description *string   `json:"description"`
	DueDate     *string   `json:"dueDate"`
	Status      string    `json:"status"`
	OwnerID     string    `json:"ownerId"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// dateLayout は、日付と文字列を変換するときの書式。
//
// Goの日時の書式は、"YYYY-MM-DD" のような記号ではなく、
// 「2006年1月2日 15時04分05秒」という決まった日時を、表したい形で書いて指定する。
// 覚え方は「1月2日 3時4分5秒 2006年」（01 02 03 04 05 06）。
const dateLayout = "2006-01-02"

func newTaskResponse(t store.Task) taskResponse {
	res := taskResponse{
		PublicID:    t.PublicID,
		Title:       t.Title,
		Description: t.Description,
		Status:      t.Status,
		OwnerID:     t.OwnerUsername,
		CreatedAt:   t.CreatedAt.UTC(),
		UpdatedAt:   t.UpdatedAt.UTC(),
	}
	if t.DueDate != nil {
		s := t.DueDate.Format(dateLayout)
		res.DueDate = &s
	}
	return res
}

// ---------------------------------------------------------------------------
// リクエストの形と入力チェック
// ---------------------------------------------------------------------------

// createTaskRequest は、POST /tasks のボディ。
//
//   - title と ownerId は必須。
//   - status は省略すると "todo"。
//   - dueDate は "2026-12-31" の形の文字列で受け取り、入力チェックで time.Time に変換する。
type createTaskRequest struct {
	Title       string  `json:"title"`
	Description *string `json:"description"`
	DueDate     *string `json:"dueDate"`
	Status      *string `json:"status"`
	OwnerID     string  `json:"ownerId"`
}

// updateTaskRequest は、PATCH /tasks/{publicId} のボディ。送られたキーだけを更新する。
//
// ownerId は含めていない（持ち主は変更できない決めごと）。
// DisallowUnknownFields により、ownerId を送ると "unknown field" の400になる。
type updateTaskRequest struct {
	Title       optional[string]  `json:"title"`
	Description optional[*string] `json:"description"`
	DueDate     optional[*string] `json:"dueDate"`
	Status      optional[string]  `json:"status"`
}

// 入力の上限。DBの列の長さ（VARCHAR(n)）と同じにしている。
const (
	maxTitleLen       = 30
	maxDescriptionLen = 255
)

// taskStatuses は、status に入れられる値の集合。
// map のキーに値を並べておくと、taskStatuses[s] で「含まれているか」を調べられる。
var taskStatuses = map[string]bool{
	store.TaskStatusTodo:  true,
	store.TaskStatusDoing: true,
	store.TaskStatusDone:  true,
}

func validateTitle(s string) error {
	if s == "" {
		return errors.New("title is required")
	}
	if utf8.RuneCountInString(s) > maxTitleLen {
		return fmt.Errorf("title must be at most %d characters", maxTitleLen)
	}
	return nil
}

// validateDescription は description を調べる。nil（null）は認め、空文字は認めない
// （値を消すときは null にそろえる。validateName と同じ考え方）。
func validateDescription(p *string) error {
	if p == nil {
		return nil
	}
	if *p == "" {
		return errors.New("description must not be empty (use null to clear it)")
	}
	if utf8.RuneCountInString(*p) > maxDescriptionLen {
		return fmt.Errorf("description must be at most %d characters", maxDescriptionLen)
	}
	return nil
}

func validateStatus(s string) error {
	if !taskStatuses[s] {
		return errors.New("status must be one of: todo, doing, done")
	}
	return nil
}

// parseDueDate は、"2026-12-31" の形の文字列を time.Time に変換する。nil（null）は nil のまま返す。
//
// time.Parse は、書式に合わない文字列や、"2026-02-30" のような存在しない日付をエラーにする。
// 書式にタイムゾーンを含めない場合、結果は UTC の 00:00:00 になる。
func parseDueDate(p *string) (*time.Time, error) {
	if p == nil {
		return nil, nil
	}
	t, err := time.Parse(dateLayout, *p)
	if err != nil {
		return nil, errors.New("dueDate must be a date in YYYY-MM-DD format")
	}
	return &t, nil
}

// toParams は、作成のリクエストを調べて、store に渡す値に変換する。
//
// 「入力チェック」と「変換」を1つの関数にまとめている。
// dueDate は文字列を time.Time にする途中でチェックも済むので、別々に書くと二度手間になるため。
func (req createTaskRequest) toParams() (store.CreateTaskParams, error) {
	if err := validateTitle(req.Title); err != nil {
		return store.CreateTaskParams{}, err
	}
	if err := validateDescription(req.Description); err != nil {
		return store.CreateTaskParams{}, err
	}
	dueDate, err := parseDueDate(req.DueDate)
	if err != nil {
		return store.CreateTaskParams{}, err
	}

	// status は省略（または null）なら、空文字のまま store に渡し、DBの既定値（todo）を使う。
	var status string
	if req.Status != nil {
		if err := validateStatus(*req.Status); err != nil {
			return store.CreateTaskParams{}, err
		}
		status = *req.Status
	}

	if req.OwnerID == "" {
		return store.CreateTaskParams{}, errors.New("ownerId is required")
	}

	return store.CreateTaskParams{
		Title:         req.Title,
		Description:   req.Description,
		DueDate:       dueDate,
		Status:        status,
		OwnerUsername: req.OwnerID,
	}, nil
}

// toParams は、更新のリクエストを調べて、store に渡す値に変換する。送られた項目だけを調べる。
func (req updateTaskRequest) toParams() (store.UpdateTaskParams, error) {
	// title と status は null にできない。
	// optional[string] は null が来ると Value が "" になるので、空文字のチェックで一緒に弾ける。
	if req.Title.Set {
		if err := validateTitle(req.Title.Value); err != nil {
			return store.UpdateTaskParams{}, err
		}
	}
	if req.Status.Set {
		if err := validateStatus(req.Status.Value); err != nil {
			return store.UpdateTaskParams{}, err
		}
	}
	if req.Description.Set {
		if err := validateDescription(req.Description.Value); err != nil {
			return store.UpdateTaskParams{}, err
		}
	}

	// dueDate は型が変わる（*string → *time.Time）ので、型変換ではなく、値を作り直す。
	dueDate := store.Optional[*time.Time]{Set: req.DueDate.Set}
	if req.DueDate.Set {
		t, err := parseDueDate(req.DueDate.Value)
		if err != nil {
			return store.UpdateTaskParams{}, err
		}
		dueDate.Value = t
	}

	return store.UpdateTaskParams{
		Title:       store.Optional[string](req.Title),
		Description: store.Optional[*string](req.Description),
		DueDate:     dueDate,
		Status:      store.Optional[string](req.Status),
	}, nil
}

// uuidPattern は、UUIDの形（8-4-4-4-12 桁の16進数）。
//
// publicId がこの形でないと、PostgreSQLは UUID 型への変換に失敗してエラー（22P02）を返す。
// そのまま store に渡すと 500 になってしまうので、先に調べて 404 にする。
// UUIDの形でない publicId のタスクは、存在しえないため。
//
// 標準ライブラリにはUUIDを扱うパッケージがないので、正規表現で調べている。
var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// publicIDFrom は、パスの {publicId} を取り出す。UUIDの形でなければ ok が false。
func publicIDFrom(r *http.Request) (id string, ok bool) {
	id = r.PathValue("publicId")
	return id, uuidPattern.MatchString(id)
}

// ---------------------------------------------------------------------------
// ハンドラー
// ---------------------------------------------------------------------------
//
// 流れは users.go のハンドラーと同じ。
//   1. リクエストを読む → 2. 入力を調べる（400）→ 3. store を呼ぶ（404 / 500）→ 4. 返す

// handleCreateTask は POST /tasks。タスクを作り、201 Created を返す。
// ownerId のユーザーがいなければ 400 を返す。
func (s *Server) handleCreateTask(w http.ResponseWriter, r *http.Request) {
	var req createTaskRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	params, err := req.toParams()
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	t, err := s.tasks.Create(r.Context(), params)
	if err != nil {
		s.writeStoreError(w, r, err, "task")
		return
	}
	w.Header().Set("Location", "/tasks/"+t.PublicID)
	writeJSON(w, http.StatusCreated, newTaskResponse(t))
}

// handleGetTask は GET /tasks/{publicId}。タスクを1件返す。
func (s *Server) handleGetTask(w http.ResponseWriter, r *http.Request) {
	id, ok := publicIDFrom(r)
	if !ok {
		writeError(w, http.StatusNotFound, "task not found")
		return
	}
	t, err := s.tasks.GetByPublicID(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, r, err, "task")
		return
	}
	writeJSON(w, http.StatusOK, newTaskResponse(t))
}

// handleUpdateTask は PATCH /tasks/{publicId}。送られた項目だけを更新し、更新後のタスクを返す。
func (s *Server) handleUpdateTask(w http.ResponseWriter, r *http.Request) {
	id, ok := publicIDFrom(r)
	if !ok {
		writeError(w, http.StatusNotFound, "task not found")
		return
	}

	var req updateTaskRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	params, err := req.toParams()
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	t, err := s.tasks.Update(r.Context(), id, params)
	if err != nil {
		s.writeStoreError(w, r, err, "task")
		return
	}
	writeJSON(w, http.StatusOK, newTaskResponse(t))
}

// handleDeleteTask は DELETE /tasks/{publicId}。タスクを削除し、204 No Content を返す。
func (s *Server) handleDeleteTask(w http.ResponseWriter, r *http.Request) {
	id, ok := publicIDFrom(r)
	if !ok {
		writeError(w, http.StatusNotFound, "task not found")
		return
	}
	if err := s.tasks.Delete(r.Context(), id); err != nil {
		s.writeStoreError(w, r, err, "task")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
