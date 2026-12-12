package main

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// MDWriter はMarkdownファイルの出力を管理する
type MDWriter struct {
	outputDir   string
	converter   *Converter
	resolveUser func(accountID string) UserInfo // accountId → 表示名とアバター。nil の場合は解決しない

	drawioEnabled  bool           // draw.io の図を SVG にするか（SetDrawioExporter を呼ぶと true）
	drawio         DrawioExporter // draw.io の図を SVG にする。使えないときは nil
	drawioErr      error          // drawio が nil の理由
	attachmentsDir string         // 添付ファイルの保存先の基準フォルダ。空なら outputDir
}

// SetDrawioExporter は draw.io の図を SVG にして本文へ埋め込むようにする。
// exporter が使えないとき（nil）は unavailable に理由を渡す。その場合、図は警告つきで PNG の表示に戻る。
// attachmentsDir は添付ファイルの保存先の基準フォルダ（設定の output.attachments_dir。空なら Markdown と同じフォルダ）
func (w *MDWriter) SetDrawioExporter(exporter DrawioExporter, unavailable error, attachmentsDir string) {
	w.drawioEnabled = true
	w.drawio = exporter
	w.drawioErr = unavailable
	w.attachmentsDir = attachmentsDir
}

// drawioSVGFunc はページの draw.io の図を SVG にする関数を返す。SetDrawioExporter を呼んでいなければ nil を返す。
// 図ファイルは、添付ファイルのダウンロードで保存されたものを読む
func (w *MDWriter) drawioSVGFunc(spaceKey, pageTitle string) drawioSVGFunc {
	if !w.drawioEnabled {
		return nil
	}
	base := w.attachmentsDir
	if base == "" {
		base = w.outputDir
	}
	dir := filepath.Join(base, spaceKey, sanitizeFilename(pageTitle))
	return func(diagramName, pageID string) ([]byte, error) {
		if w.drawio == nil {
			if w.drawioErr != nil {
				return nil, w.drawioErr
			}
			return nil, errors.New("draw.io のコマンドを使えません")
		}
		src := filepath.Join(dir, sanitizeFilename(diagramName))
		if _, err := os.Stat(src); err != nil {
			return nil, errors.New("図ファイルが保存されていません（--download-attachments を付けて移行してください）")
		}
		pageIndex := 0
		if pageID != "" {
			var err error
			if pageIndex, err = drawioPageIndex(src, pageID); err != nil {
				return nil, err
			}
		}
		return w.drawio.ExportSVG(src, pageIndex)
	}
}

// NewMDWriter は新しいMDWriterを作成する
func NewMDWriter(outputDir string, converter *Converter, resolveUser func(accountID string) UserInfo) *MDWriter {
	if resolveUser != nil && converter != nil {
		// 本文のメンションで表示名が空のとき、accountId から表示名を引く
		converter.SetUserNameResolver(func(accountID string) string { return resolveUser(accountID).Name })
	}
	return &MDWriter{
		outputDir:   outputDir,
		converter:   converter,
		resolveUser: resolveUser,
	}
}

// WritePage はページをMarkdownファイルとして書き出す
func (w *MDWriter) WritePage(page *Page, spaceKey, spaceTitle, parentTitle string, labels []Label, comments []Comment, attachments []Attachment) error {
	// 出力ディレクトリ: outputDir/SPACE_KEY/PAGE_TITLE/
	safeTitle := sanitizeFilename(page.Title)
	pageDir := filepath.Join(w.outputDir, spaceKey, safeTitle)
	if err := os.MkdirAll(pageDir, 0755); err != nil {
		return fmt.Errorf("出力ディレクトリの作成に失敗しました: %w", err)
	}

	// Markdown本文の生成
	content, files, err := w.generateContent(page, spaceKey, spaceTitle, parentTitle, labels, comments, attachments)
	if err != nil {
		return fmt.Errorf("markdownコンテンツ生成エラー: %w", err)
	}

	// 本文が参照するファイル（ロードマップや draw.io の SVG）を先に書き出す。
	// 途中で失敗しても、本文が存在しないファイルを参照したまま残らないようにするため
	keep := map[string]bool{}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(pageDir, f.Name), f.Data, 0644); err != nil {
			return fmt.Errorf("ファイル書き出しエラー (%s): %w", f.Name, err)
		}
		keep[f.Name] = true
	}

	// index.mdに書き出し
	mdPath := filepath.Join(pageDir, "index.md")
	if err := os.WriteFile(mdPath, []byte(content), 0644); err != nil {
		return fmt.Errorf("markdownファイル書き出しエラー: %w", err)
	}

	// 前回の変換で書き出し、今回は使わなくなったファイルを消す。
	// 同じフォルダには添付ファイルも置かれるので、添付と同じ名前のものは消さない
	for _, a := range attachments {
		keep[sanitizeFilename(a.Title)] = true
	}
	for _, pattern := range []string{roadmapFilePrefix + "*.svg", drawioFilePrefix + "*.svg", avatarFilePrefix + "*"} {
		stale, err := filepath.Glob(filepath.Join(pageDir, pattern))
		if err != nil {
			return fmt.Errorf("古いファイルの検索に失敗しました: %w", err)
		}
		for _, p := range stale {
			if keep[filepath.Base(p)] {
				continue
			}
			// アバターは、この変換器が付けた名前（avatar-<12 桁の 16 進数>.<拡張子>）のものだけを消す
			if strings.HasPrefix(pattern, avatarFilePrefix) && !avatarFileRe.MatchString(filepath.Base(p)) {
				continue
			}
			if err := os.Remove(p); err != nil {
				return fmt.Errorf("古いファイルの削除に失敗しました: %w", err)
			}
		}
	}

	return nil
}

// WriteSpaceIndex はスペースのセクションの _index.md（outputDir/SPACE_KEY/_index.md）を書き出す。
// Hugo はセクションのタイトルを _index.md の title から取る。_index.md が無いとディレクトリ名
// （スペースキー）を複数形にしたもの（例: "SCRUMs"）になるため、スペース名を title にする。
// スペース名が空ならスペースキーを使う。再移行のたびに上書きし、スペース名の変更を反映する。
func (w *MDWriter) WriteSpaceIndex(spaceKey, spaceTitle string) error {
	spaceDir := filepath.Join(w.outputDir, spaceKey)
	if err := os.MkdirAll(spaceDir, 0755); err != nil {
		return fmt.Errorf("スペースのディレクトリの作成に失敗しました: %w", err)
	}
	title := spaceTitle
	if title == "" {
		title = spaceKey
	}

	var sb strings.Builder
	sb.WriteString("+++\n")
	fmt.Fprintf(&sb, "title = %q\n", title)
	fmt.Fprintf(&sb, "space = %q\n", spaceKey)
	if spaceTitle != "" {
		fmt.Fprintf(&sb, "space_title = %q\n", spaceTitle)
	}
	sb.WriteString("+++\n")

	if err := os.WriteFile(filepath.Join(spaceDir, "_index.md"), []byte(sb.String()), 0644); err != nil {
		return fmt.Errorf("スペースの _index.md の書き出しエラー: %w", err)
	}
	return nil
}

// WriteFolder はConfluenceのフォルダを「レンダリングされないページ」スタブとして書き出す。
// Hugoの build.render = "never" によりURLもHTMLも生成されないが、
// list = "always" によりテンプレートのページ一覧には現れるため、サイドバーのツリーに使える。
func (w *MDWriter) WriteFolder(folder *Folder, spaceKey, spaceTitle string) error {
	folderDir, err := w.folderDir(folder, spaceKey)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(folderDir, 0755); err != nil {
		return fmt.Errorf("フォルダディレクトリの作成に失敗しました: %w", err)
	}

	var sb strings.Builder
	sb.WriteString("+++\n")
	fmt.Fprintf(&sb, "title = %q\n", folder.Title)
	fmt.Fprintf(&sb, "space = %q\n", spaceKey)
	if spaceTitle != "" {
		fmt.Fprintf(&sb, "space_title = %q\n", spaceTitle)
	}
	fmt.Fprintf(&sb, "page_id = %q\n", folder.ID)
	if folder.ParentID != "" {
		fmt.Fprintf(&sb, "parent_id = %q\n", folder.ParentID)
	}
	fmt.Fprintf(&sb, "weight = %d\n", frontMatterWeight(folder.Position))
	sb.WriteString("is_folder = true\n")
	sb.WriteString("[build]\n")
	sb.WriteString("  render = \"never\"\n")
	sb.WriteString("  list = \"always\"\n")
	sb.WriteString("+++\n")

	mdPath := filepath.Join(folderDir, "index.md")
	if err := os.WriteFile(mdPath, []byte(sb.String()), 0644); err != nil {
		return fmt.Errorf("フォルダスタブ書き出しエラー: %w", err)
	}

	return nil
}

// folderDir はフォルダスタブの出力先ディレクトリを返す。
// 同名ディレクトリに既にページやフォルダが存在する場合、
// 安全性を最優先に以下の順で判定する:
// 1. ファイルが存在しない → プライマリディレクトリを使用
// 2. ファイルが自分自身のスタブ（同じ page_id で is_folder=true） → プライマリディレクトリを再利用（冪等性）
// 3. ファイルが別コンテンツ → フォールバック "<タイトル>_<フォルダID>" を試す
// 4. フォールバックも使えない → エラー（データ破損を避けるため黙って上書きしない）
func (w *MDWriter) folderDir(folder *Folder, spaceKey string) (string, error) {
	safeTitle := sanitizeFilename(folder.Title)
	dir := filepath.Join(w.outputDir, spaceKey, safeTitle)

	data, err := os.ReadFile(filepath.Join(dir, "index.md"))
	if err != nil {
		if os.IsNotExist(err) {
			return dir, nil // 未使用のディレクトリ名なのでそのまま使う
		}
		return "", fmt.Errorf("既存ファイルの確認に失敗しました (%s): %w", dir, err)
	}

	// 自分自身のスタブなら同じディレクトリを再利用する（再実行時の冪等性）
	if isSelfFolderStub(data, folder.ID) {
		return dir, nil
	}

	// プライマリは使えない。フォールバック先を試す
	fallbackDir := filepath.Join(w.outputDir, spaceKey, fmt.Sprintf("%s_%s", safeTitle, folder.ID))
	fallbackData, err := os.ReadFile(filepath.Join(fallbackDir, "index.md"))
	if err != nil {
		if os.IsNotExist(err) {
			return fallbackDir, nil // フォールバックが未使用なので使用可
		}
		return "", fmt.Errorf("フォールバックディレクトリの確認に失敗しました (%s): %w", fallbackDir, err)
	}

	// フォールバック先も存在する。自分自身のスタブか確認
	if isSelfFolderStub(fallbackData, folder.ID) {
		return fallbackDir, nil
	}

	// プライマリもフォールバックも他人のコンテンツを持っている
	return "", fmt.Errorf("フォルダ %q を出力できるディレクトリがありません: プライマリ %q と フォールバック %q の両方にコンテンツが存在しています", folder.Title, dir, fallbackDir)
}

// isSelfFolderStub は、与えられたファイルデータが「このフォルダ自身のスタブ」かどうかを判定する。
// フロントマター内に page_id が一致し、かつ is_folder = true がある場合のみ true を返す。
// これにより、他の無関係なページの本文中に偶然 page_id という文字列が含まれていても
// 誤認を防ぐことができる。
func isSelfFolderStub(data []byte, folderID string) bool {
	frontMatter := extractFrontMatter(data)
	if frontMatter == "" {
		return false // フロントマターがない、または壊れている
	}

	// フロントマター内に page_id と is_folder = true の両方が含まれるか確認
	pageIDMatch := fmt.Sprintf("page_id = %q", folderID)
	return strings.Contains(frontMatter, pageIDMatch) && strings.Contains(frontMatter, "is_folder = true")
}

// extractFrontMatter はMarkdownファイルのフロントマター（最初の +++ から次の +++ まで）を抽出する。
// フロントマターが無い場合や壊れている場合は空文字列を返す。
func extractFrontMatter(data []byte) string {
	s := string(data)
	if !strings.HasPrefix(s, "+++\n") {
		return "" // フロントマターが存在しない
	}

	// 最初の "+++" をスキップして、次の "+++" を探す
	rest := s[4:] // "+++\n" の4文字をスキップ
	idx := strings.Index(rest, "\n+++")
	if idx == -1 {
		return "" // 閉じの "+++" が見つからない（壊れたファイル）
	}

	return rest[:idx] // フロントマター内容（最後の改行含む）
}

// generateContent はMarkdownコンテンツ全体を生成する
// 本文と一緒にページのフォルダへ書き出すファイルもあわせて返す
func (w *MDWriter) generateContent(page *Page, spaceKey, spaceTitle, parentTitle string, labels []Label, comments []Comment, attachments []Attachment) (string, []PageFile, error) {
	var sb strings.Builder

	// 本文を先に変換する（ページプロパティを front matter に書くため）
	attachmentMap := buildAttachmentMap(attachments)
	res, convErr := w.converter.ConvertADFPageWith(page.Body.AtlasDocFormat.Value, adfOptions{
		attachmentMap: attachmentMap,
		drawioSVG:     w.drawioSVGFunc(spaceKey, page.Title),
	})
	if convErr != nil {
		slog.Warn("本文の変換に失敗したため元のADF JSONを出力します", "pageTitle", page.Title, "error", convErr)
	}
	for _, msg := range res.Warnings {
		slog.Warn("変換時の警告", "pageTitle", page.Title, "detail", msg)
	}

	// 本文と一緒に書き出すファイル（ロードマップ・draw.io の SVG、ダウンロードしたアバター）
	files := res.Files

	// Front Matter
	// 作成者は、表示名を引けたときだけ出す。
	// 引けないとき（convert コマンドで deletedUsers に無い人、API の失敗）は表示名が accountId のままで、
	// それをすべてのページのタイトルの下に出しても役に立たないため
	var author, authorAvatar string
	if creatorID := pageCreatorID(page); w.resolveUser != nil && creatorID != "" {
		if name, icon := w.pageUser(creatorID, &files); name != creatorID {
			author, authorAvatar = name, icon
		}
	}
	sb.WriteString(w.generateFrontMatter(page, spaceKey, spaceTitle, parentTitle, labels, res.Properties, author, authorAvatar))

	// ページ本文
	if convErr != nil {
		// 変換エラーの場合は生 ADF JSON をコードブロックとして出力
		sb.WriteString("\n<!-- 変換エラーのため元のADF JSONを表示します -->\n")
		sb.WriteString("```json\n")
		sb.WriteString(page.Body.AtlasDocFormat.Value)
		sb.WriteString("\n```\n")
	} else {
		sb.WriteString("\n")
		sb.WriteString(res.Markdown)
		sb.WriteString("\n")
	}

	// 添付ファイルセクション
	sb.WriteString(renderAttachmentSection(attachments))

	// コメントセクション
	if len(comments) > 0 {
		sb.WriteString("\n## コメント\n\n")
		// コメントはテーマの comment ショートコードで出す（投稿者のアバター・名前・日時と本文）。
		// 返信は depth（返信の深さ）を渡し、テーマが字下げする
		for _, comment := range comments {
			depth := comment.Depth
			if depth < 0 {
				depth = 0
			}
			authorID := comment.Version.AuthorID
			name, icon := w.pageUser(authorID, &files)
			if name == "" {
				name = "unknown"
			}

			fmt.Fprintf(&sb, `{{< comment name=%s`, shortcodeParam(name))
			if icon != "" {
				fmt.Fprintf(&sb, ` icon=%s`, shortcodeParam(icon))
			}
			fmt.Fprintf(&sb, ` created=%s`, shortcodeParam(formatDate(comment.Version.CreatedAt)))
			if depth > 0 {
				fmt.Fprintf(&sb, ` depth="%d"`, depth)
			}
			sb.WriteString(" >}}\n")

			commentMarkdown, err := w.converter.Convert(comment.Body.Storage.Value)
			if err != nil {
				fmt.Fprintf(&sb, "<!-- 変換エラー: %v -->\n", err)
			} else {
				sb.WriteString(commentMarkdown)
				sb.WriteString("\n")
			}
			sb.WriteString("{{< /comment >}}\n\n")
		}
	}

	return sb.String(), files, nil
}

// generateFrontMatter はHugo Front Matter (TOML形式) を生成する
// author・authorAvatar はページの作成者の表示名とアバター（空なら出力しない）
func (w *MDWriter) generateFrontMatter(page *Page, spaceKey, spaceTitle, parentTitle string, labels []Label, props []PageProperty, author, authorAvatar string) string {
	var sb strings.Builder

	sb.WriteString("+++\n")
	fmt.Fprintf(&sb, "title = %q\n", page.Title)

	// 作成日時
	if page.Version.CreatedAt != "" {
		date := formatDateForFrontMatter(page.Version.CreatedAt)
		fmt.Fprintf(&sb, "date = %q\n", date)
		fmt.Fprintf(&sb, "lastmod = %q\n", date)
	}

	fmt.Fprintf(&sb, "space = %q\n", spaceKey)
	if spaceTitle != "" {
		fmt.Fprintf(&sb, "space_title = %q\n", spaceTitle)
	}
	fmt.Fprintf(&sb, "page_id = %q\n", page.ID)

	// ページの作成者。テーマがタイトルの下にアバターと名前を表示する
	if author != "" {
		fmt.Fprintf(&sb, "author = %q\n", author)
		if authorAvatar != "" {
			fmt.Fprintf(&sb, "author_avatar = %q\n", authorAvatar)
		}
	}

	if parentTitle != "" {
		fmt.Fprintf(&sb, "parent = %q\n", parentTitle)
	}

	// 階層構造用: 親のID（ページ・フォルダ共通）とサイドバーの並び順
	if page.ParentID != "" {
		fmt.Fprintf(&sb, "parent_id = %q\n", page.ParentID)
	}
	fmt.Fprintf(&sb, "weight = %d\n", frontMatterWeight(page.Position))

	// ラベル
	if len(labels) > 0 {
		labelNames := make([]string, 0, len(labels))
		for _, l := range labels {
			labelNames = append(labelNames, fmt.Sprintf("%q", l.Name))
		}
		fmt.Fprintf(&sb, "labels = [%s]\n", strings.Join(labelNames, ", "))
	}

	// Confluence WebUI URL
	if page.Links.WebUI != "" {
		fmt.Fprintf(&sb, "confluence_url = %q\n", page.Links.WebUI)
	}

	// ページプロパティ（details マクロ）。TOML の配列テーブルなので必ず最後に書く
	for _, p := range props {
		sb.WriteString("[[properties]]\n")
		fmt.Fprintf(&sb, "  key = %q\n", p.Key)
		fmt.Fprintf(&sb, "  value = %q\n", p.Value)
	}

	sb.WriteString("+++\n")

	return sb.String()
}

// formatDate は日時文字列を読みやすい形式に変換する
func formatDate(dateStr string) string {
	if dateStr == "" {
		return ""
	}
	t, err := time.Parse(time.RFC3339, dateStr)
	if err != nil {
		// RFC3339でパースできない場合はそのまま返す
		// Confluenceの日付形式 "2024-01-01T00:00:00.000Z" を試みる
		t, err = time.Parse("2006-01-02T15:04:05.000Z", dateStr)
		if err != nil {
			return dateStr
		}
	}
	return t.Format("2006-01-02 15:04:05")
}

// formatDateForFrontMatter はFront Matter用の日時形式に変換する
func formatDateForFrontMatter(dateStr string) string {
	if dateStr == "" {
		return ""
	}
	t, err := time.Parse(time.RFC3339, dateStr)
	if err != nil {
		t, err = time.Parse("2006-01-02T15:04:05.000Z", dateStr)
		if err != nil {
			return dateStr
		}
	}
	return t.UTC().Format(time.RFC3339)
}

// renderAttachmentSection は添付ファイル欄（見出しと一覧）を返す。添付が無ければ空文字を返す。
// 画像以外は箇条書き、画像はその場に表示する。画像は前後を空行で区切り、
// 直前の箇条書きの項目に取り込まれないようにする。
// リンク先はダウンロード時の保存名（サニタイズ後）にし、空白・括弧・# などをエンコードする。
// draw.io の図ファイルは、ブラウザで開くと XML の中身が表示されるだけなので、ダウンロードするリンクにする。
// draw.io のプレビュー画像は、図を本文に表示していて解像度も低いので、一覧に出さない（ファイルは保存したまま残す）
func renderAttachmentSection(attachments []Attachment) string {
	if len(attachments) == 0 {
		return ""
	}
	// draw.io のプレビュー画像（<図ファイルの名前>.png）。図は本文に表示していて、解像度も低いので、一覧に出さない
	drawioPreviews := map[string]bool{}
	for _, att := range attachments {
		if att.MediaType == drawioMediaType {
			drawioPreviews[att.Title+".png"] = true
		}
	}
	var blocks []string
	inList := false
	for _, att := range attachments {
		if drawioPreviews[att.Title] {
			continue
		}
		text := escapeLinkText(att.Title)
		dest := markdownLinkDest(sanitizeFilename(att.Title))
		if IsImageFile(att.Title) {
			blocks = append(blocks, "!["+text+"]("+dest+")")
			inList = false
			continue
		}
		item := "- [" + text + "](" + dest + ")"
		if att.MediaType == drawioMediaType {
			item = "- " + drawioDownloadLink(att.Title)
		}
		if inList {
			blocks[len(blocks)-1] += "\n" + item
		} else {
			blocks = append(blocks, item)
		}
		inList = true
	}
	// プレビュー画像を外しても、元の図ファイルは必ず残るので、一覧が空になることはない
	return "\n## 添付ファイル\n\n" + strings.Join(blocks, "\n\n") + "\n"
}

// buildAttachmentMap は添付ファイル一覧から UUID → ファイル名マップを構築する。
// 添付一覧が不明（nil。中間ファイルからの convert）のときだけ nil を返し、
// 取得できた一覧が 0 件のときは空の map を返す（draw.io のプレビュー画像の有無の判定に使う）
func buildAttachmentMap(attachments []Attachment) map[string]string {
	if attachments == nil {
		return nil
	}
	m := make(map[string]string, len(attachments))
	for _, a := range attachments {
		m[a.ID] = a.Title
	}
	return m
}

// frontMatterWeight は Confluence の position を Hugo の weight に変換する。
// Hugo の weight 昇順ソートでは 0 が先頭に来てしまうため必ず 1 以上にし、
// position が取得できない場合は 9999 として末尾に寄せる。
func frontMatterWeight(position *int) int {
	if position == nil {
		return 9999
	}
	weight := *position + 1
	if weight < 1 {
		weight = 1
	}
	return weight
}
