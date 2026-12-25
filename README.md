# go-web-lab

## セットアップ

[mise](https://mise.jdx.dev/) でGo・golangci-lint・lefthookのバージョンを管理しています。

```sh
mise install       # ツール一式をインストール
mise run hooks:install  # git hooks (lefthook) を有効化
```

シークレット検知には[git-secrets](https://github.com/awslabs/git-secrets)を使用しています。検知パターンはリポジトリの`.git/config`に保存されるため、クローンごとに以下を実行してください（未実行の場合、`pre-commit`のsecretsチェックは何も検知しません）。

```sh
brew install git-secrets   # 未インストールの場合
git secrets --register-aws # AWSキー等の標準パターンを登録
```

## タスク

```sh
mise run fmt    # gofmt
mise run vet    # go vet
mise run lint   # golangci-lint
mise run test   # go test
mise run bench  # go test -bench (ベンチマーク)
mise run build  # go build
mise run tidy   # go mod tidy
```

`mise tasks` で一覧を確認できます。

## git hooks

lefthookで以下を自動実行します。

- `pre-commit`: シークレット検知(git-secrets) → fmt/lint(変更されたGoファイルのみ)
- `pre-push`: go test

## データベース (PostgreSQL)

Docker ComposeでPostgreSQL 18を起動します。接続情報は`.env`で上書きできます（未作成の場合はデフォルト値を使用）。

```sh
cp .env.example .env   # 任意
mise run db:up         # 起動 (healthyになるまで待機)
mise run db:migrate    # マイグレーションを適用
mise run db:psql       # psqlで接続
mise run db:down       # 停止
mise run db:reset      # 停止してデータも削除
```

- 接続文字列(ホストから): `postgres://app:password@localhost:5433/app?sslmode=disable`
  - ホスト側のポートは、`5433`にしています
- miseのタスクは`.env`を読み込み、`DATABASE_URL`が未設定なら上記の接続文字列を使います

### マイグレーション

サードパーティのツールは使わず、自作の仕組み(`internal/migrate`)で管理しています。

- `migrations/<連番>_<説明>.sql` を追加すると、ファイル名順に適用されます（例: `0002_add_tasks_status_check.sql`）
- 適用済みのものは`schema_migrations`テーブルに記録され、再実行されません
- 1ファイルを1トランザクションで実行し、失敗したらそこで止まります
- 適用済みのファイルは書き換えず、変更は新しいファイルとして追加してください
- ロールバック(down)はありません。戻す場合も新しいマイグレーションを追加します

## APIサーバー

```sh
mise run run                             # ローカルで起動 (:8080)
curl localhost:8080/healthz              # {"status":"ok"}

docker compose --profile app up --build  # コンテナで起動 (migrate → api の順に実行)
```

### エンドポイント

API仕様の詳細は [`docs/openapi.yml`](docs/openapi.yml)（OpenAPI 3.1）にあります。

| メソッド | パス | 内容 | 主なステータス |
|---|---|---|---|
| GET | `/healthz` | サーバーとDBの稼働確認 | 200 / 503 |
| POST | `/users` | ユーザーを作成 | 201 / 400 / 409 |
| GET | `/users/{username}` | ユーザーを取得 | 200 / 404 |
| PATCH | `/users/{username}` | ユーザーを部分更新 | 200 / 400 / 404 / 409 |
| DELETE | `/users/{username}` | ユーザーを削除 | 204 / 404 / 409 |
| GET | `/users/{username}/tasks` | ユーザーのタスク一覧 | 200 / 404 |
| POST | `/tasks` | タスクを作成 | 201 / 400 |
| GET | `/tasks/{publicId}` | タスクを取得 | 200 / 404 |
| PATCH | `/tasks/{publicId}` | タスクを部分更新 | 200 / 400 / 404 |
| DELETE | `/tasks/{publicId}` | タスクを削除 | 204 / 404 |

エラーはすべて `{"error": "メッセージ"}` の形で返します。

```sh
curl -X POST localhost:8080/users -d '{"username":"alice","email":"alice@example.com"}'
curl -X PATCH localhost:8080/users/alice -d '{"email":null,"firstName":"Alice"}'
curl -X POST localhost:8080/tasks -d '{"title":"write report","dueDate":"2026-12-31","ownerId":"alice"}'
curl -X PATCH localhost:8080/tasks/<publicId> -d '{"status":"done"}'
```

## テスト

`DATABASE_URL`が設定されていると、実際のDBを使う結合テストも実行されます（使い捨てのスキーマを作るので既存のデータには触れません）。未設定の場合はスキップされます。

```sh
mise run test
```
