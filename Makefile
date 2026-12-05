.PHONY: build test coverage lint clean sync-and-build hugo-serve

# ビルド
build:
	go build -o migConfluence .

# 実行（サンプル: 単一ページ取得）
run-page:
	LOG_LEVEL=DEBUG go run . page --page-id 5931010 -c config.toml

# 実行（サンプル: スペース全ページ取得）
run-space:
	LOG_LEVEL=DEBUG go run . space --space-key SCRUM -c config.toml

# テスト
test:
	go test -v ./...

# テストカバレッジ
coverage:
	go test -cover ./...
	go test -coverprofile=coverage.out ./...
	go tool cover -html=coverage.out -o coverage.html

# リント
lint:
	golangci-lint run

clean:
	rm -f migConfluence coverage.out coverage.html debug.log

# Hugo サイト: Confluence データ取得 → ビルド → Pagefind インデックス生成
# 移行するスペースは設定ファイルの space_keys（無ければ default_space_key）で決まる。
# SPACE_KEYS=A,B を渡すと --space-key として使う（例: make sync-and-build SPACE_KEYS='SCRUM,~<アカウント ID>'）。
# 失敗したスペースがあると migConfluence が 0 以外で終わり、Hugo のビルドに進まない。
# 移行の出力先（設定ファイルの markdown_dir）が hugo-site/content と別のディレクトリのときだけ、
# 出力を hugo-site/content にコピーする。同じディレクトリかその中なら、移行が直接書いているのでコピーしない
# （コピーすると、別のディレクトリに残っている古い出力で新しい出力を上書きしてしまう）
SPACE_KEYS ?=
HUGO_CONTENT := hugo-site/content
sync-and-build: build
	./migConfluence space $(if $(SPACE_KEYS),--space-key '$(SPACE_KEYS)')
	mkdir -p $(HUGO_CONTENT)
	@src="$$(./migConfluence hugo-copy-source --hugo-content $(HUGO_CONTENT))" || exit 1; \
	if [ -n "$$src" ]; then \
		echo "移行の出力を $(HUGO_CONTENT) にコピーします: $$src"; \
		cp -r "$$src/." $(HUGO_CONTENT)/; \
	else \
		echo "移行の出力先が $(HUGO_CONTENT) またはその中なので、コピーしません"; \
	fi
	cd hugo-site && hugo --minify
	npx pagefind --site hugo-site/public
	@echo "完了: hugo-site/public/ を社内サーバーに配置してください"

# Hugo 開発サーバー（ローカル確認用、Pagefind なし）
hugo-serve:
	cd hugo-site && hugo server --bind 0.0.0.0
