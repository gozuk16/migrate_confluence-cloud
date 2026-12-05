package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/urfave/cli/v3"
)

func main() {
	// ログレベルの設定（環境変数 LOG_LEVEL で制御）
	logLevel := slog.LevelInfo
	if level := os.Getenv("LOG_LEVEL"); level == "DEBUG" {
		logLevel = slog.LevelDebug
	}

	// ログ出力先の設定
	var logWriter io.Writer = os.Stderr

	// DEBUG レベルの場合はファイルにも出力
	if logLevel == slog.LevelDebug {
		logFile, err := os.OpenFile("debug.log", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
		if err != nil {
			log.Printf("警告: ログファイルの作成に失敗しました: %v\n", err)
		} else {
			// 終了直前のクローズなので、失敗は標準エラーに出すだけにする
			// （slog.SetDefault 後は log も debug.log に書くため、クローズ済みのファイルを避けて os.Stderr に直接書く）
			defer func() {
				if cerr := logFile.Close(); cerr != nil {
					fmt.Fprintf(os.Stderr, "警告: ログファイルのクローズに失敗しました: %v\n", cerr)
				}
			}()
			logWriter = io.MultiWriter(os.Stderr, logFile)
		}
	}

	// slog のセットアップ
	logger := slog.New(slog.NewTextHandler(logWriter, &slog.HandlerOptions{
		Level: logLevel,
	}))
	slog.SetDefault(logger)

	if logLevel == slog.LevelDebug {
		// 標準出力はコマンドの結果（hugo-copy-source のコピー元など）に使うため、案内は標準エラーに出す
		fmt.Fprintln(os.Stderr, "デバッグモード: ログを debug.log に保存します")
	}

	app := &cli.Command{
		Name:  "migConfluence",
		Usage: "Confluence CloudのページをAPIで取得してMarkdownに変換する",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:    "config",
				Aliases: []string{"c"},
				Value:   "config.toml",
				Usage:   "設定ファイルのパス",
			},
		},
		Commands: []*cli.Command{
			{
				Name:    "page",
				Aliases: []string{"p"},
				Usage:   "単一ページを取得してMarkdownに変換する",
				Flags: []cli.Flag{
					&cli.StringFlag{
						Name:     "page-id",
						Aliases:  []string{"id"},
						Usage:    "ページID",
						Required: true,
					},
					&cli.BoolFlag{
						Name:    "recursive",
						Aliases: []string{"r"},
						Usage:   "子ページも再帰的に取得する",
					},
					&cli.BoolFlag{
						Name:  "save-intermediate",
						Value: true,
						Usage: "中間ファイル（Confluence Storage Format）を保存する（デフォルト: true）",
					},
					&cli.BoolFlag{
						Name:  "download-attachments",
						Usage: "添付ファイルをダウンロードする",
					},
				},
				Action: fetchPage,
			},
			{
				Name:    "space",
				Aliases: []string{"s"},
				Usage:   "スペース内の全ページを取得してMarkdownに変換する（複数のスペースを順に処理できる）",
				Flags: []cli.Flag{
					spaceKeysFlag(),
					&cli.BoolFlag{
						Name:  "save-intermediate",
						Value: true,
						Usage: "中間ファイル（Confluence Storage Format）を保存する（デフォルト: true）",
					},
					&cli.BoolFlag{
						Name:  "download-attachments",
						Usage: "添付ファイルをダウンロードする",
					},
				},
				Action: fetchSpace,
			},
			{
				Name:    "convert",
				Aliases: []string{"conv"},
				Usage:   "保存済み中間ファイルからMarkdownに変換する（APIアクセス不要）",
				Flags: []cli.Flag{
					&cli.StringFlag{
						Name:    "space-key",
						Aliases: []string{"k"},
						Usage:   "変換対象スペースキー（省略時は全スペース）",
					},
				},
				Action: convertFromIntermediate,
			},
			hugoCopySourceCommand(),
		},
	}

	if err := app.Run(context.Background(), os.Args); err != nil {
		fmt.Fprintf(os.Stderr, "エラー: %v\n", err)
		os.Exit(1)
	}
}

// fetchPage は単一ページを取得してMarkdownに変換するコマンドハンドラ
func fetchPage(ctx context.Context, cmd *cli.Command) error {
	cfg, err := LoadConfig(cmd.Root().String("config"))
	if err != nil {
		return fmt.Errorf("設定ファイルの読み込みに失敗しました: %w", err)
	}

	pageID := cmd.String("page-id")
	recursive := cmd.Bool("recursive")
	saveIntermediate := cmd.Bool("save-intermediate")
	downloadAttachments := cmd.Bool("download-attachments")

	client := NewConfluenceClient(cfg.Confluence.URL, cfg.Confluence.Email, cfg.Confluence.APIToken)
	conv := NewConverter(cfg.Display.IgnoredMacros, cfg.DeletedUsers)
	writer := NewMDWriter(cfg.Output.MarkdownDir, conv, func(accountID string) UserInfo {
		return client.GetUser(accountID, cfg.DeletedUsers)
	})
	setupDrawio(writer, cfg)

	var intermediateSaver *IntermediateSaver
	if saveIntermediate {
		intermediateSaver = NewIntermediateSaver(cfg.Output.IntermediateDir)
	}

	var downloader *Downloader
	if downloadAttachments {
		downloader = NewDownloader(cfg.Confluence.Email, cfg.Confluence.APIToken)
	}

	if err := processPage(client, writer, intermediateSaver, downloader, cfg, pageID, recursive); err != nil {
		return err
	}

	// 未対応要素レポートの出力
	reportPath := filepath.Join(cfg.Output.MarkdownDir, "unsupported_elements.md")
	if writeErr := conv.WriteUnsupportedReport(reportPath); writeErr != nil {
		slog.Warn("未対応要素レポート出力エラー", "error", writeErr)
	}

	return nil
}

// processPage は1ページとオプションで子ページを処理する
func processPage(client *ConfluenceClient, writer *MDWriter, intermediateSaver *IntermediateSaver, downloader *Downloader, cfg *Config, pageID string, recursive bool) error {
	slog.Info("ページ取得中", "pageID", pageID)

	// ページ取得
	page, err := client.GetPage(pageID)
	if err != nil {
		return fmt.Errorf("ページ取得エラー: %w", err)
	}

	// スペース情報取得
	space, err := client.GetSpaceByID(page.SpaceID)
	if err != nil {
		slog.Warn("スペース情報取得エラー", "spaceID", page.SpaceID, "error", err)
		space = &Space{ID: page.SpaceID, Key: page.SpaceID}
	}

	// ラベル取得
	labels, err := client.GetPageLabels(pageID)
	if err != nil {
		slog.Warn("ラベル取得エラー", "pageID", pageID, "error", err)
		labels = []Label{}
	}

	// コメント取得
	comments, err := client.GetPageFooterCommentsWithReplies(pageID)
	if err != nil {
		slog.Warn("コメント取得エラー", "pageID", pageID, "error", err)
		comments = []Comment{}
	}

	// 添付ファイル取得
	attachments, err := client.GetPageAttachments(pageID)
	if err != nil {
		slog.Warn("添付ファイル取得エラー", "pageID", pageID, "error", err)
		// nil は「添付一覧が不明」を表す（buildAttachmentMap 参照）。
		// 空のスライスにすると「添付 0 件」と扱われ、draw.io の図がリンクだけになってしまう
		attachments = nil
	}
	// draw.io の編集中の下書きは、ダウンロードも添付ファイル欄への表示もしない
	attachments = excludeDrawioDrafts(attachments)

	// 親ページのタイトルを取得
	parentTitle := ""
	if page.ParentID != "" {
		parentPage, err := client.GetPage(page.ParentID)
		if err == nil {
			parentTitle = parentPage.Title
		}
	}

	// 中間ファイルの保存
	if intermediateSaver != nil {
		if err := intermediateSaver.SavePage(page, space.Key, labels); err != nil {
			slog.Warn("中間ファイル保存エラー", "pageID", pageID, "error", err)
		}
		if len(comments) > 0 {
			if err := intermediateSaver.SaveComments(page.Title, space.Key, comments); err != nil {
				slog.Warn("コメント中間ファイル保存エラー", "pageID", pageID, "error", err)
			}
		}
	}

	// 添付ファイルのダウンロード
	if downloader != nil && len(attachments) > 0 {
		attachmentsDir := getAttachmentsDir(cfg, space.Key, page.Title)
		downloadedFiles, err := downloader.DownloadAttachments(cfg.Confluence.URL, attachments, attachmentsDir)
		if err != nil {
			// 失敗した添付は、保存済みのファイルがあればそれを使って変換を続ける
			slog.Warn("添付ファイルダウンロードエラー（失敗した添付は、保存済みの古いファイルがあればそれで変換を続けます）",
				"pageID", pageID, "succeeded", len(downloadedFiles), "error", err)
		} else {
			slog.Info("添付ファイルダウンロード完了", "count", len(downloadedFiles))
		}
	}

	// Markdown生成
	if err := writer.WritePage(page, space.Key, space.Name, parentTitle, labels, comments, attachments); err != nil {
		return fmt.Errorf("markdown生成エラー: %w", err)
	}

	fmt.Printf("変換完了: %s/%s (%s)\n", space.Key, page.Title, pageID)

	// 子ページの再帰処理
	if recursive {
		childPages, err := client.GetChildPages(pageID)
		if err != nil {
			slog.Warn("子ページ取得エラー", "pageID", pageID, "error", err)
			return nil
		}
		for _, childPage := range childPages {
			if err := processPage(client, writer, intermediateSaver, downloader, cfg, childPage.ID, recursive); err != nil {
				slog.Warn("子ページ処理エラー", "pageID", childPage.ID, "error", err)
			}
		}
	}

	return nil
}

// spaceKeysFlag は space コマンドの --space-key フラグを返す。
// 複数回の指定とカンマ区切り（urfave/cli のスライスフラグの既定の区切り文字）で、複数のスペースを受け取る
func spaceKeysFlag() *cli.StringSliceFlag {
	return &cli.StringSliceFlag{
		Name:    "space-key",
		Aliases: []string{"k"},
		Usage:   "スペースキー（複数回の指定とカンマ区切りが可能。省略時は設定ファイルの space_keys、それも無ければ default_space_key を使用）",
	}
}

// fetchSpace は指定されたスペースの全ページを取得するコマンドハンドラ。
// スペースは引数・設定ファイルの順に決め（ResolveSpaceKeys）、指定の順番に処理する
func fetchSpace(ctx context.Context, cmd *cli.Command) error {
	cfg, err := LoadConfig(cmd.Root().String("config"))
	if err != nil {
		return fmt.Errorf("設定ファイルの読み込みに失敗しました: %w", err)
	}

	spaceKeys := ResolveSpaceKeys(cmd.StringSlice("space-key"), cfg.Search)

	saveIntermediate := cmd.Bool("save-intermediate")
	downloadAttachments := cmd.Bool("download-attachments")

	client := NewConfluenceClient(cfg.Confluence.URL, cfg.Confluence.Email, cfg.Confluence.APIToken)
	conv := NewConverter(cfg.Display.IgnoredMacros, cfg.DeletedUsers)
	writer := NewMDWriter(cfg.Output.MarkdownDir, conv, func(accountID string) UserInfo {
		return client.GetUser(accountID, cfg.DeletedUsers)
	})
	setupDrawio(writer, cfg)

	var intermediateSaver *IntermediateSaver
	if saveIntermediate {
		intermediateSaver = NewIntermediateSaver(cfg.Output.IntermediateDir)
	}

	var downloader *Downloader
	if downloadAttachments {
		downloader = NewDownloader(cfg.Confluence.Email, cfg.Confluence.APIToken)
	}

	migrateErr := migrateSpaces(spaceKeys, func(spaceKey string) error {
		return migrateSpace(client, writer, intermediateSaver, downloader, cfg, spaceKey)
	})

	// 未対応要素レポートの出力（全スペース分をまとめて 1 つにする。失敗したスペースがあっても出力する）
	if len(spaceKeys) > 0 {
		reportPath := filepath.Join(cfg.Output.MarkdownDir, "unsupported_elements.md")
		if writeErr := conv.WriteUnsupportedReport(reportPath); writeErr != nil {
			slog.Warn("未対応要素レポート出力エラー", "error", writeErr)
		}
	}

	return migrateErr
}

// migrateSpaces はスペースを指定の順番に migrate で処理する。
// 1 つのスペースで失敗しても残りのスペースを続け、最後に失敗したスペースをまとめてエラーで返す
// （コマンドは 0 以外で終わる）。成功したスペースの出力はそのまま残る。
func migrateSpaces(spaceKeys []string, migrate func(spaceKey string) error) error {
	if len(spaceKeys) == 0 {
		return fmt.Errorf("スペースキーを指定してください（--space-key、または設定ファイルの space_keys・default_space_key）")
	}

	var failed []string
	for i, key := range spaceKeys {
		if len(spaceKeys) > 1 {
			fmt.Printf("=== スペース [%d/%d]: %s\n", i+1, len(spaceKeys), key)
		}
		if err := migrate(key); err != nil {
			slog.Error("スペースの移行に失敗しました（残りのスペースは続けます）", "spaceKey", key, "error", err)
			failed = append(failed, fmt.Sprintf("%s: %v", key, err))
		}
	}

	if len(failed) > 0 {
		return fmt.Errorf("%d/%d スペースの移行に失敗しました: %s", len(failed), len(spaceKeys), strings.Join(failed, "; "))
	}
	return nil
}

// migrateSpace は 1 つのスペースの全ページとフォルダを取得して出力する。
// ページ単位の失敗は警告にして続け、スペース自体やページ一覧を取得できないときはエラーを返す
func migrateSpace(client *ConfluenceClient, writer *MDWriter, intermediateSaver *IntermediateSaver, downloader *Downloader, cfg *Config, spaceKey string) error {
	// スペース情報取得
	space, err := client.GetSpaceByKey(spaceKey)
	if err != nil {
		return fmt.Errorf("スペース取得エラー: %w", err)
	}

	slog.Info("スペース取得完了", "key", space.Key, "name", space.Name)

	// スペース内の全ページ取得
	pages, err := client.GetPages(space.ID)
	if err != nil {
		return fmt.Errorf("ページ一覧取得エラー: %w", err)
	}

	fmt.Printf("スペース %s (%s): %d ページ\n", space.Name, space.Key, len(pages))

	// トップページとサイドバーにスペース名を出すため、セクションの _index.md を書き出す
	if err := writer.WriteSpaceIndex(space.Key, space.Name); err != nil {
		slog.Warn("スペースの _index.md 出力エラー（トップページとサイドバーには、スペース名ではなくスペースキーを複数形にした名前が出る）", "spaceKey", space.Key, "error", err)
	}

	// 各ページを処理
	for i, page := range pages {
		fmt.Printf("[%d/%d] 処理中: %s (%s)\n", i+1, len(pages), page.Title, page.ID)
		if err := processPage(client, writer, intermediateSaver, downloader, cfg, page.ID, false); err != nil {
			slog.Warn("ページ処理エラー", "pageID", page.ID, "title", page.Title, "error", err)
		}
	}

	// フォルダの収集と出力（ページの親を辿って必要なフォルダだけ取得する）
	folders := CollectFolders(client, pages)
	if len(folders) > 0 {
		fmt.Printf("フォルダ: %d 件\n", len(folders))
		for _, folder := range folders {
			if err := writer.WriteFolder(&folder, space.Key, space.Name); err != nil {
				slog.Warn("フォルダ出力エラー", "folderID", folder.ID, "title", folder.Title, "error", err)
			}
		}
	}

	fmt.Printf("完了: %s (%s) の %d ページを変換しました\n", space.Name, space.Key, len(pages))
	return nil
}

// convertFromIntermediate は保存済み中間ファイルからMarkdownを生成するコマンドハンドラ
func convertFromIntermediate(ctx context.Context, cmd *cli.Command) error {
	cfg, err := LoadConfig(cmd.Root().String("config"))
	if err != nil {
		return fmt.Errorf("設定ファイルの読み込みに失敗しました: %w", err)
	}

	spaceKeyFilter := cmd.String("space-key")

	intermediateSaver := NewIntermediateSaver(cfg.Output.IntermediateDir)
	conv := NewConverter(cfg.Display.IgnoredMacros, cfg.DeletedUsers)
	// convert はオフライン変換のため API でのユーザー解決は行わず、deletedUsers マッピングのみで解決する。
	// アバターは取得しない（テーマが名前の頭文字を表示する）
	writer := NewMDWriter(cfg.Output.MarkdownDir, conv, func(accountID string) UserInfo {
		if name, ok := cfg.DeletedUsers[accountID]; ok {
			return UserInfo{Name: name}
		}
		return UserInfo{Name: accountID}
	})
	setupDrawio(writer, cfg)

	// 中間ファイルディレクトリを走査
	intermediateDir := cfg.Output.IntermediateDir
	entries, err := os.ReadDir(intermediateDir)
	if err != nil {
		return fmt.Errorf("中間ファイルディレクトリの読み込みに失敗しました (%s): %w", intermediateDir, err)
	}

	totalConverted := 0

	for _, spaceEntry := range entries {
		if !spaceEntry.IsDir() {
			continue
		}
		spaceKey := spaceEntry.Name()

		// スペースフィルタ
		if spaceKeyFilter != "" && spaceKey != spaceKeyFilter {
			continue
		}

		pages, err := intermediateSaver.ListPages(spaceKey)
		if err != nil {
			slog.Warn("ページ一覧取得エラー", "spaceKey", spaceKey, "error", err)
			continue
		}

		fmt.Printf("スペース %s: %d ページ\n", spaceKey, len(pages))

		for i, pageTitle := range pages {
			fmt.Printf("[%d/%d] 変換中: %s\n", i+1, len(pages), pageTitle)

			page, labels, err := intermediateSaver.LoadPage(spaceKey, pageTitle)
			if err != nil {
				slog.Warn("ページ読み込みエラー", "spaceKey", spaceKey, "pageTitle", pageTitle, "error", err)
				continue
			}

			comments, err := intermediateSaver.LoadComments(spaceKey, pageTitle)
			if err != nil {
				slog.Warn("コメント読み込みエラー", "error", err)
				comments = []Comment{}
			}

			if err := writer.WritePage(page, spaceKey, "", "", labels, comments, nil); err != nil {
				slog.Warn("Markdown生成エラー", "pageTitle", pageTitle, "error", err)
				continue
			}

			totalConverted++
		}
	}

	fmt.Printf("完了: 合計 %d ページを変換しました\n", totalConverted)

	// 未対応要素レポートの出力
	reportPath := filepath.Join(cfg.Output.MarkdownDir, "unsupported_elements.md")
	if writeErr := conv.WriteUnsupportedReport(reportPath); writeErr != nil {
		slog.Warn("未対応要素レポート出力エラー", "error", writeErr)
	}

	return nil
}

// setupDrawio は draw.io の図を SVG にして埋め込むように writer を設定する。
// draw.io デスクトップ版のコマンドが見つからなくても移行は続け、図は警告つきで PNG の表示に戻る
func setupDrawio(writer *MDWriter, cfg *Config) {
	cli, err := NewDrawioCLI(cfg.Drawio.CLIPath)
	if err != nil {
		writer.SetDrawioExporter(nil, err, cfg.Output.AttachmentsDir)
		return
	}
	writer.SetDrawioExporter(cli, nil, cfg.Output.AttachmentsDir)
}

// getAttachmentsDir は添付ファイルの保存先ディレクトリを返す
func getAttachmentsDir(cfg *Config, spaceKey, pageTitle string) string {
	if cfg.Output.AttachmentsDir != "" {
		return filepath.Join(cfg.Output.AttachmentsDir, spaceKey, sanitizeFilename(pageTitle))
	}
	// デフォルトはMarkdownディレクトリ内のページディレクトリ
	return filepath.Join(cfg.Output.MarkdownDir, spaceKey, sanitizeFilename(pageTitle))
}
