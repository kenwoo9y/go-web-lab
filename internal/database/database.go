// Package database は、PostgreSQLへの接続を作る処理をまとめる。
//
// アプリ本体は標準ライブラリの database/sql だけを使い、
// PostgreSQL固有の通信は「ドライバ」(pgx) に任せる。
// database/sql は「どのDBにも共通の窓口」で、実際にDBと話す部分は含んでいない。
// ドライバを差し替えれば、アプリのコードを変えずに別のドライバへ移ることもできる。
package database

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	// ブランクインポート (_) は「パッケージ内の名前は使わないが、読み込みはする」という意味。
	// パッケージを読み込むと、そのパッケージの init 関数が自動で実行される。
	// pgx/v5/stdlib の init は sql.Register("pgx", ドライバ) を呼び、
	// database/sql に "pgx" という名前でドライバを登録する。
	// そのため、下の sql.Open("pgx", ...) で使えるようになる。
	_ "github.com/jackc/pgx/v5/stdlib"
)

// Open は、DBに接続して疎通を確認した *sql.DB を返す。
//
// *sql.DB は「1本の接続」ではなく「コネクションプール（接続の置き場）」。
// 複数のゴルーチンから同時に使っても安全なので、アプリ全体で1つだけ作って使い回す。
// リクエストのたびに Open / Close してはいけない（毎回接続し直すことになり遅い）。
//
// 第1引数に context.Context を受け取るのは Go の慣習。
// 呼び出し元がキャンセルやタイムアウトを伝えられるようにするためで、
// 引数の名前は ctx、並びは必ず最初にする。
func Open(ctx context.Context, url string) (*sql.DB, error) {
	// sql.Open は、実はまだDBに接続しない。
	// ドライバ名と接続文字列を確かめて、プールを用意するだけ。
	// 実際の接続は、最初にクエリを実行するとき（または下の Ping のとき）に作られる。
	// そのため、ここでエラーが出なくても、接続できるとは限らない。
	db, err := sql.Open("pgx", url)
	if err != nil {
		// fmt.Errorf の %w は、元のエラーを「包んで」返す書き方（Go 1.13以降）。
		// 呼び出し側は errors.Is / errors.As で中のエラーを調べられる。
		// %v を使うと文字列になるだけで、元のエラーとのつながりが失われる。
		// "open database: ..." のように、何をしていて失敗したかを前に付けると、
		// ログを見たときに原因をたどりやすい。
		return nil, fmt.Errorf("open database: %w", err)
	}

	// コネクションプールの設定。
	//   - SetMaxOpenConns: 同時に開く接続の上限。既定値は0（無制限）。
	//     無制限のままだと、アクセスが集中したときにDB側の接続上限
	//     （PostgreSQLの既定は max_connections=100）を使い切るおそれがある。
	//   - SetMaxIdleConns: 使っていない接続を、いくつまで閉じずに残しておくか。既定値は2。
	//     少なすぎると、接続を閉じては作り直すことになり遅くなる。
	//     MaxOpenConns と同じ値にしておくのが一般的。
	//   - SetConnMaxIdleTime: 使われないまま、この時間が過ぎた接続は閉じる。
	//     アクセスが少ない時間帯に、接続を無駄に持ち続けないための設定。
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(10)
	db.SetConnMaxIdleTime(5 * time.Minute)

	// 起動時に一度 Ping して、本当に接続できるかをここで確かめる。
	// こうしておくと、接続情報が間違っていたときに、最初のリクエストではなく
	// 起動時点で分かる（早く失敗させる＝fail fast）。
	//
	// context.WithTimeout は、元の ctx を受け継ぎつつ「5秒で期限切れ」になる新しい ctx を作る。
	// 戻り値の cancel は必ず呼ぶ。呼ばないと、期限が来るまでタイマーなどが残り続ける
	// （go vet の lostcancel チェックが警告する）。
	// defer は、この関数を抜けるときに実行される。どの return で抜けても必ず呼ばれる。
	//
	// ここでは引数の ctx を、同じ名前の新しい ctx で上書き（シャドーイング）している。
	// これ以降で元の ctx を誤って使わないようにするための、よくある書き方。
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		// 失敗したらプールを閉じてから返す。呼び出し側は err を受け取ったとき、
		// db が nil なので Close できない。ここで片付けないと後始末されない。
		// Close のエラーは、すでに失敗を返す場面なので _ で明示的に捨てている。
		_ = db.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	return db, nil
}
