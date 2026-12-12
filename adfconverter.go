package main

import (
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// ADFNode は Atlas Doc Format のドキュメントノード
type ADFNode struct {
	Type    string         `json:"type"`
	Attrs   map[string]any `json:"attrs,omitempty"`
	Content []ADFNode      `json:"content,omitempty"`
	Marks   []ADFMark      `json:"marks,omitempty"`
	Text    string         `json:"text,omitempty"`
}

// ADFMark はインラインフォーマットマーク
type ADFMark struct {
	Type  string         `json:"type"`
	Attrs map[string]any `json:"attrs,omitempty"`
}

// adfRenderer は ADF ノードツリーを Markdown に変換する
type adfRenderer struct {
	attachmentMap map[string]string             // media UUID → ファイル名
	properties    []PageProperty                // details マクロから集めたページプロパティ（出現順）
	seenProps     map[string]bool               // 収集済みの項目名
	warnings      []string                      // 変換時の警告（呼び出し側がログに出す）
	files         []PageFile                    // 本文と一緒にページのフォルダへ書き出すファイル（ロードマップの SVG など）
	drawioSVG     drawioSVGFunc                 // draw.io の図を SVG にする。nil なら SVG にせず PNG で表示する
	drawioFiles   map[string]drawioFile         // SVG にした draw.io の図（名前とページの ID）→ 書き出すファイル
	userName      func(accountID string) string // メンションの表示名を accountId から引く。nil なら accountId を出す
}

// drawioSVGFunc は draw.io の図（添付ファイル名）を、ページに直接埋め込める SVG にして返す。
// pageID は SVG にする図のページの ID（図ファイルの <diagram id="…">）。空なら 1 ページ目。
// 図ファイルにそのページが無いときは errDrawioPageNotFound を返す
type drawioSVGFunc func(diagramName, pageID string) ([]byte, error)

// adfOptions は ADF の変換に渡す、ページごとの情報
type adfOptions struct {
	attachmentMap map[string]string             // media UUID → ファイル名。添付一覧が不明なら nil
	drawioSVG     drawioSVGFunc                 // draw.io の図を SVG にする。nil なら SVG にせず PNG で表示する
	userName      func(accountID string) string // メンションの表示名が空のとき、accountId から表示名を引く。nil なら accountId を出す
}

// adfResult はページ本文の変換結果
type adfResult struct {
	Markdown   string
	Properties []PageProperty
	Warnings   []string
	Files      []PageFile
}

// PageFile は本文と一緒にページのフォルダへ書き出すファイル
type PageFile struct {
	Name string
	Data []byte
}

// convertADF は ADF JSON 文字列を Markdown に変換するエントリーポイント
func convertADF(adfJSON string, attachmentMap map[string]string) (string, error) {
	res, err := convertADFPage(adfJSON, attachmentMap)
	return res.Markdown, err
}

// convertADFPage は ADF JSON 文字列を Markdown に変換し、ページプロパティと警告もあわせて返す
func convertADFPage(adfJSON string, attachmentMap map[string]string) (adfResult, error) {
	return convertADFPageWith(adfJSON, adfOptions{attachmentMap: attachmentMap})
}

// convertADFPageWith は convertADFPage に加えて、ページごとの情報（opts）を受け取る
func convertADFPageWith(adfJSON string, opts adfOptions) (adfResult, error) {
	if adfJSON == "" {
		return adfResult{}, nil
	}
	var root ADFNode
	if err := json.Unmarshal([]byte(adfJSON), &root); err != nil {
		return adfResult{}, fmt.Errorf("ADF JSONパースエラー: %w", err)
	}
	r := &adfRenderer{attachmentMap: opts.attachmentMap, drawioSVG: opts.drawioSVG, userName: opts.userName}
	md := strings.TrimSpace(r.renderNode(root, ""))
	return adfResult{Markdown: md, Properties: r.properties, Warnings: r.warnings, Files: r.files}, nil
}

// renderNode はノードタイプに応じて変換を dispatch する
func (r *adfRenderer) renderNode(node ADFNode, indent string) string {
	switch node.Type {
	case "doc":
		return r.renderBlockChildren(node.Content, indent)
	case "paragraph":
		text := r.renderInlineNodes(node.Content)
		if align := alignmentStyle(node); align != "" && text != "" {
			return `<div style="text-align: ` + align + `">` + "\n\n" + text + "\n\n</div>"
		}
		return text
	case "text":
		return r.renderText(node)
	case "hardBreak":
		return "\n"
	case "heading":
		return r.renderHeading(node)
	case "bulletList":
		return r.renderBulletList(node, indent)
	case "orderedList":
		return r.renderOrderedList(node, indent)
	case "blockquote":
		return r.renderBlockquote(node)
	case "rule":
		return "---"
	case "codeBlock":
		return r.renderCodeBlock(node)
	case "panel":
		return r.renderPanel(node)
	case "table":
		return r.renderTable(node)
	case "taskList":
		return r.renderTaskList(node, indent)
	case "decisionList":
		return r.renderDecisionList(node)
	case "expand", "nestedExpand":
		return r.renderExpand(node)
	case "mediaSingle", "mediaGroup":
		return r.renderMediaContainer(node)
	case "layoutSection":
		return r.renderLayoutSection(node, indent)
	case "layoutColumn":
		return r.renderLayoutColumn(node, indent)
	case "extension", "inlineExtension":
		return r.renderExtension(node)
	case "bodiedExtension":
		return r.renderBodiedExtension(node)
	case "blockCard":
		return r.renderCard(node)
	case "embedCard":
		return r.renderEmbedCard(node)
	default:
		return ""
	}
}

// renderBlockChildren はブロック要素の子ノードを空行区切りで結合する
func (r *adfRenderer) renderBlockChildren(nodes []ADFNode, indent string) string {
	var parts []string
	for _, n := range nodes {
		if s := r.renderNode(n, indent); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "\n\n")
}

// delimiterMarks は text ノードが持つ強調のマーク（太字・斜体・取り消し線）を外側から順に返す。
// code/link/subsup/underline を含むノードと text 以外のノードはグループ化対象外（ok=false）
func delimiterMarks(node ADFNode) ([]string, bool) {
	if node.Type != "text" {
		return nil, false
	}
	present := map[string]bool{}
	for _, m := range node.Marks {
		switch m.Type {
		case "strong", "em", "strike":
			present[m.Type] = true
		case "code", "link", "subsup", "underline":
			return nil, false
		}
	}
	var marks []string
	for _, k := range emphasisKinds {
		if present[k.mark] {
			marks = append(marks, k.mark)
		}
	}
	return marks, true
}

// textColorOf はノードの textColor マークを返す（無いときは ok=false）
func textColorOf(node ADFNode) (ADFMark, bool) {
	for _, m := range node.Marks {
		if m.Type == "textColor" {
			return m, true
		}
	}
	return ADFMark{}, false
}

// renderColorText は文字色のマークを適用したテキストを返す
// （強調はまとまりの単位で renderInlineNodes が適用する）
func (r *adfRenderer) renderColorText(node ADFNode) string {
	text := node.Text
	for i := len(node.Marks) - 1; i >= 0; i-- {
		if node.Marks[i].Type == "textColor" {
			text = applyTextColor(text, node.Marks[i])
		}
	}
	return text
}

// inlineSegment は段落の中の 1 区間。強調のまとまりか、それ以外の変換済みの文字列
type inlineSegment struct {
	text  string   // 強調でない区間の変換済みの文字列
	marks []string // 強調のまとまりのマーク（外側から順）。空なら強調でない区間
	lead  string   // 強調のまとまりの先頭の空白（区切りの外に出す）
	core  string   // 強調のまとまりの中身
	trail string   // 強調のまとまりの末尾の空白（区切りの外に出す）
	color *ADFMark // まとまり全体が同じ文字色のとき、その textColor（区切りの外側に span を置く）
}

// firstRune は区間を出力したときの先頭の文字を返す（空なら ok=false）。
// 強調のまとまりは、区切りか HTML タグのどちらで出すかが決まっていないので、どちらでも記号になる '<' を返す
func (s inlineSegment) firstRune() (rune, bool) {
	if len(s.marks) == 0 {
		if s.text == "" {
			return 0, false
		}
		r, _ := utf8.DecodeRuneInString(s.text)
		return r, true
	}
	if s.lead != "" {
		r, _ := utf8.DecodeRuneInString(s.lead)
		return r, true
	}
	if s.core == "" {
		if s.trail == "" {
			return 0, false
		}
		r, _ := utf8.DecodeRuneInString(s.trail)
		return r, true
	}
	return '<', true
}

// renderInlineNodes はインライン要素を連結する。
// 同じ強調のマークを持つ隣接テキストノードは 1 つのまとまりにしてから強調する。
// 区切り（`**` など）は前後の文字から強調として成立するかを判定し、成立しないときは HTML タグで出す
func (r *adfRenderer) renderInlineNodes(nodes []ADFNode) string {
	segs := r.inlineSegments(nodes)
	var sb strings.Builder
	for i, seg := range segs {
		if len(seg.marks) == 0 {
			sb.WriteString(seg.text)
			continue
		}
		sb.WriteString(seg.lead)
		if seg.core != "" {
			if seg.color != nil {
				// 区切りの外側が span のタグ（記号）になるので、区切りは必ず成立する
				sb.WriteString(applyTextColor(openDelims(seg.marks)+seg.core+closeDelims(seg.marks), *seg.color))
			} else {
				prev := boundaryRune
				if out := sb.String(); out != "" {
					prev, _ = utf8.DecodeLastRuneInString(out)
				}
				next := boundaryRune
				if seg.trail != "" {
					next, _ = utf8.DecodeRuneInString(seg.trail)
				} else {
					for _, s := range segs[i+1:] {
						if r, ok := s.firstRune(); ok {
							next = r
							break
						}
					}
				}
				sb.WriteString(renderEmphasis(prev, seg.core, seg.marks, next))
			}
		}
		sb.WriteString(seg.trail)
	}
	return sb.String()
}

// inlineSegments はインライン要素を、強調のまとまりとそれ以外の区間に分ける
func (r *adfRenderer) inlineSegments(nodes []ADFNode) []inlineSegment {
	var segs []inlineSegment
	for i := 0; i < len(nodes); {
		marks, ok := delimiterMarks(nodes[i])
		if !ok || len(marks) == 0 {
			segs = append(segs, inlineSegment{text: r.renderInline(nodes[i])})
			i++
			continue
		}
		sig := strings.Join(marks, ",")
		j := i
		for j < len(nodes) {
			m2, ok2 := delimiterMarks(nodes[j])
			if !ok2 || strings.Join(m2, ",") != sig {
				break
			}
			j++
		}
		segs = append(segs, r.emphasisSegment(nodes[i:j], marks))
		i = j
	}
	return segs
}

// emphasisSegment は同じ強調のマークを持つテキストノードの並びを 1 つのまとまりにする。
// 並び全体が同じ文字色なら、文字色の span は区切りの外側に置くため、中身には付けない
func (r *adfRenderer) emphasisSegment(nodes []ADFNode, marks []string) inlineSegment {
	color, sameColor := textColorOf(nodes[0])
	if sameColor && applyTextColor("", color) == "" {
		sameColor = false // 不正な色は span にしない
	}
	for _, n := range nodes[1:] {
		c, ok := textColorOf(n)
		if !ok || c.Attrs["color"] != color.Attrs["color"] {
			sameColor = false
			break
		}
	}
	var raw strings.Builder
	for _, n := range nodes {
		raw.WriteString(n.Text)
	}
	lead, core, trail := splitSurroundingSpace(raw.String())
	seg := inlineSegment{marks: marks, lead: lead, core: core, trail: trail}
	if core == "" {
		return seg
	}
	if sameColor {
		seg.color = &color
		return seg
	}
	// 文字色が混ざるときは、ノードごとに span を付けてから、先頭・末尾の空白を外に出す
	var colored strings.Builder
	for _, n := range nodes {
		colored.WriteString(r.renderColorText(n))
	}
	seg.lead, seg.core, seg.trail = splitSurroundingSpace(colored.String())
	return seg
}

// renderInline はインライン要素を変換する
func (r *adfRenderer) renderInline(node ADFNode) string {
	switch node.Type {
	case "text":
		return r.renderText(node)
	case "hardBreak":
		return "\n"
	case "mention":
		return r.renderMention(node)
	case "emoji":
		return r.renderEmoji(node)
	case "status":
		return r.renderStatus(node)
	case "date":
		return r.renderDate(node)
	case "inlineCard":
		return r.renderCard(node)
	case "mediaInline":
		return r.renderMediaInline(node)
	case "inlineExtension":
		// 段落内のマクロは従来どおり出力しない。draw.io の図だけは表示する
		if isDrawioMacro(node) {
			return r.renderDrawio(node)
		}
		return ""
	default:
		return ""
	}
}

// wrapDelimiter は前後の空白（NBSP を含む）を区切りの外側に保ったまま text を区切りで囲む。
// 空白だけの text には区切りを付けない
func wrapDelimiter(text, delimiter string) string {
	lead, core, trail := splitSurroundingSpace(text)
	if core == "" {
		return text
	}
	return lead + delimiter + core + delimiter + trail
}

// alignmentStyle は段落の alignment マークを CSS text-align 値に変換する
func alignmentStyle(node ADFNode) string {
	for _, m := range node.Marks {
		if m.Type != "alignment" || m.Attrs == nil {
			continue
		}
		switch m.Attrs["align"] {
		case "center":
			return "center"
		case "end":
			return "right"
		}
	}
	return ""
}

// colorRe は正当な hex カラー値（#RGB〜#RRGGBBAA）のみを許可する。
// 未検証の値を HTML 属性へ連結すると属性突破によるスクリプト注入を許してしまうため必須。
var colorRe = regexp.MustCompile(`^#[0-9a-fA-F]{3,8}$`)

// applyTextColor は textColor マークを span タグに変換する。
// color 値が正規の hex 形式でない場合は span を生成せず text をそのまま返す
func applyTextColor(text string, mark ADFMark) string {
	color, _ := mark.Attrs["color"].(string)
	if color == "" || !colorRe.MatchString(color) {
		return text
	}
	return `<span style="color: ` + color + `">` + text + `</span>`
}

// renderText はテキストノードにマークを適用して変換する。
// 強調（太字・斜体・取り消し線）は最も内側に置く。外側がリンク・タグ（記号）になるので区切りが必ず成立する。
// インラインコードと組み合わさる強調は、コードの中に区切りを入れられないので、コードの外側を HTML タグで囲む
func (r *adfRenderer) renderText(node ADFNode) string {
	var emph []string
	isCode := false
	for _, k := range emphasisKinds {
		for _, m := range node.Marks {
			if m.Type == k.mark {
				emph = append(emph, k.mark)
				break
			}
		}
	}
	for _, m := range node.Marks {
		if m.Type == "code" {
			isCode = true
		}
	}

	var text string
	if isCode {
		text = codeSpan(node.Text)
		if len(emph) > 0 && text != "" {
			text = wrapHTMLEmphasis(text, emph)
		}
	} else {
		text = node.Text
		for i := len(emph) - 1; i >= 0; i-- {
			k, _ := emphasisKindOf(emph[i])
			text = wrapDelimiter(text, k.delim)
		}
	}

	// 強調・コード以外のマークを逆順に適用（内側から外側へラップ）
	for i := len(node.Marks) - 1; i >= 0; i-- {
		mark := node.Marks[i]
		switch mark.Type {
		case "underline":
			text = "<u>" + text + "</u>"
		case "link":
			href := ""
			if mark.Attrs != nil {
				if h, ok := mark.Attrs["href"].(string); ok {
					href = convertInternalURL(h)
				}
			}
			text = "[" + text + "](" + href + ")"
		case "subsup":
			tag := "sup"
			if mark.Attrs != nil {
				if t, ok := mark.Attrs["type"].(string); ok && t == "sub" {
					tag = "sub"
				}
			}
			text = "<" + tag + ">" + text + "</" + tag + ">"
		case "textColor":
			text = applyTextColor(text, mark)
			// backgroundColor, annotation はテキストのみ保持
		}
	}
	return text
}

// internalURLRe は Confluence 内部ページ URL のパターン
var internalURLRe = regexp.MustCompile(`/wiki/spaces/[^/]+/pages/\d+/([^#?]+)`)

// convertInternalURL は絶対 Confluence URL を相対パスに変換する
func convertInternalURL(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	matches := internalURLRe.FindStringSubmatch(parsed.Path)
	if len(matches) < 2 {
		return rawURL
	}
	title, err := url.PathUnescape(matches[1])
	if err != nil {
		return rawURL
	}
	relPath := sanitizeFilename(title) + "/index.md"
	if parsed.Fragment != "" {
		relPath += "#" + parsed.Fragment
	}
	return relPath
}

func (r *adfRenderer) renderHeading(node ADFNode) string {
	level := 1
	if node.Attrs != nil {
		if l, ok := node.Attrs["level"].(float64); ok {
			level = int(l)
		}
	}
	prefix := strings.Repeat("#", level)
	return prefix + " " + r.renderInlineNodes(node.Content)
}

func (r *adfRenderer) renderBulletList(node ADFNode, indent string) string {
	var lines []string
	for _, item := range node.Content {
		if item.Type == "listItem" {
			lines = append(lines, r.renderListItem(item, indent, "- "))
		}
	}
	return strings.Join(lines, "\n")
}

func (r *adfRenderer) renderOrderedList(node ADFNode, indent string) string {
	var lines []string
	for i, item := range node.Content {
		if item.Type == "listItem" {
			lines = append(lines, r.renderListItem(item, indent, fmt.Sprintf("%d. ", i+1)))
		}
	}
	return strings.Join(lines, "\n")
}

// renderListItem はリスト項目を変換する。子要素のインデントはマーカー幅から算出する
func (r *adfRenderer) renderListItem(node ADFNode, indent string, prefix string) string {
	childIndent := indent + strings.Repeat(" ", len(prefix))
	var lines []string
	first := true
	for _, child := range node.Content {
		switch child.Type {
		case "paragraph":
			text := r.renderInlineNodes(child.Content)
			if first {
				lines = append(lines, indent+prefix+text)
				first = false
			} else {
				lines = append(lines, childIndent+text)
			}
		case "bulletList":
			lines = append(lines, r.renderBulletList(child, childIndent))
		case "orderedList":
			lines = append(lines, r.renderOrderedList(child, childIndent))
		case "codeBlock":
			blockLines := strings.Split(r.renderCodeBlock(child), "\n")
			rest := blockLines
			if first {
				lines = append(lines, indent+prefix+blockLines[0])
				rest = blockLines[1:]
				first = false
			}
			for _, bl := range rest {
				lines = append(lines, childIndent+bl)
			}
		}
	}
	return strings.Join(lines, "\n")
}

func (r *adfRenderer) renderBlockquote(node ADFNode) string {
	inner := r.renderBlockChildren(node.Content, "")
	var sb strings.Builder
	for line := range strings.SplitSeq(inner, "\n") {
		if line == "" {
			sb.WriteString(">\n")
		} else {
			sb.WriteString("> " + line + "\n")
		}
	}
	return strings.TrimRight(sb.String(), "\n")
}

func (r *adfRenderer) renderCodeBlock(node ADFNode) string {
	lang := ""
	if node.Attrs != nil {
		if l, ok := node.Attrs["language"].(string); ok {
			lang = l
		}
	}
	var sb strings.Builder
	for _, child := range node.Content {
		if child.Type == "text" {
			sb.WriteString(child.Text)
		}
	}
	return "```" + lang + "\n" + sb.String() + "\n```"
}

// tableCellData はグリッド展開後のセル情報
type tableCellData struct {
	content string
	align   string // "": 未指定, "center": 中央, "end": 右寄せ
}

// intAttr は attrs から正の整数属性を取得する（欠落・非数値・0以下は defaultVal）
func intAttr(node ADFNode, key string, defaultVal int) int {
	if node.Attrs != nil {
		if v, ok := node.Attrs[key].(float64); ok && int(v) > 0 {
			return int(v)
		}
	}
	return defaultVal
}

// cellAlignment はセル内段落の alignment マークから配置を返す（"" / "center" / "end"）
func cellAlignment(cell ADFNode) string {
	for _, child := range cell.Content {
		if child.Type != "paragraph" {
			continue
		}
		for _, m := range child.Marks {
			if m.Type == "alignment" && m.Attrs != nil {
				if a, ok := m.Attrs["align"].(string); ok {
					return a
				}
			}
		}
	}
	return ""
}

func (r *adfRenderer) renderTable(node ADFNode) string {
	adfRows := make([]ADFNode, 0, len(node.Content))
	for _, row := range node.Content {
		if row.Type == "tableRow" {
			adfRows = append(adfRows, row)
		}
	}
	if len(adfRows) == 0 {
		return ""
	}

	// 1行目に tableHeader が1つでもあればヘッダー行とみなす
	hasHeader := false
	for _, cell := range adfRows[0].Content {
		if cell.Type == "tableHeader" {
			hasHeader = true
			break
		}
	}

	// 仮想グリッド展開: rowspan/colspan の占有位置を空セルで確保して列ずれを防ぐ
	var grid [][]*tableCellData
	ensureCell := func(row, col int) {
		for len(grid) <= row {
			grid = append(grid, nil)
		}
		for len(grid[row]) <= col {
			grid[row] = append(grid[row], nil)
		}
	}
	for ri, row := range adfRows {
		col := 0
		for _, cell := range row.Content {
			if cell.Type != "tableCell" && cell.Type != "tableHeader" {
				continue
			}
			ensureCell(ri, col)
			for grid[ri][col] != nil {
				col++
				ensureCell(ri, col)
			}
			colspan := intAttr(cell, "colspan", 1)
			rowspan := intAttr(cell, "rowspan", 1)
			for dr := 0; dr < rowspan; dr++ {
				for dc := 0; dc < colspan; dc++ {
					ensureCell(ri+dr, col+dc)
					grid[ri+dr][col+dc] = &tableCellData{}
				}
			}
			grid[ri][col] = &tableCellData{
				content: r.renderCellContent(cell),
				align:   cellAlignment(cell),
			}
			col += colspan
		}
	}

	width := 0
	for _, row := range grid {
		if len(row) > width {
			width = len(row)
		}
	}
	if width == 0 {
		return ""
	}

	colAligns := make([]string, width)
	for i := 0; i < width; i++ {
		for _, row := range grid {
			if i < len(row) && row[i] != nil && row[i].align != "" {
				colAligns[i] = row[i].align
				break
			}
		}
	}

	var sb strings.Builder
	writeRow := func(row []*tableCellData) {
		sb.WriteString("|")
		for i := 0; i < width; i++ {
			content := ""
			if i < len(row) && row[i] != nil {
				content = row[i].content
			}
			sb.WriteString(" " + content + " |")
		}
		sb.WriteString("\n")
	}
	writeSeparator := func() {
		sb.WriteString("|")
		for i := 0; i < width; i++ {
			switch colAligns[i] {
			case "center":
				sb.WriteString(" :---: |")
			case "end":
				sb.WriteString(" ---: |")
			default:
				sb.WriteString(" --- |")
			}
		}
		sb.WriteString("\n")
	}

	rows := grid
	if hasHeader {
		writeRow(rows[0])
		writeSeparator()
		rows = rows[1:]
	} else {
		// ヘッダー無しテーブル: 空ヘッダー行を自動生成する
		writeRow(nil)
		writeSeparator()
	}
	for _, row := range rows {
		writeRow(row)
	}
	return strings.TrimRight(sb.String(), "\n")
}

// renderCellContent はセル内のブロック要素群を GFM セル用の1行文字列に変換する。
// GFM で表現できないブロック要素はセル内 HTML として埋め込む（migrate_jira-cloud 方式）。
func (r *adfRenderer) renderCellContent(cell ADFNode) string {
	var parts []string
	for _, child := range cell.Content {
		if s := r.renderCellBlock(child); s != "" {
			parts = append(parts, s)
		}
	}
	joined := strings.Join(parts, "<br>")
	// hardBreak 等が残した改行をすべて <br> に置換してから | をエスケープする
	joined = strings.ReplaceAll(joined, "\n", "<br>")
	return escapeCellPipes(joined)
}

// escapeCellPipes はセルの区切りと解釈されないよう、セルの内容の | を \| にする。
// ショートコードの呼び出し（{{< … >}}）の中の | はそのまま残す。Hugo は Markdown を解釈する前に
// ショートコードを取り出すので、中の | がセルを区切ることはなく、\| にするとバックスラッシュが引数の値に入る
// （draw.io の図の名前に | があると、拡大表示が「a\|b.drawio」を読みに行く）。
// 閉じていない {{< は本文の文字として扱い、| をエスケープする
func escapeCellPipes(s string) string {
	var sb strings.Builder
	for {
		start := strings.Index(s, "{{<")
		if start < 0 {
			break
		}
		end := shortcodeEnd(s, start)
		if end < 0 {
			break
		}
		sb.WriteString(strings.ReplaceAll(s[:start], "|", `\|`))
		sb.WriteString(s[start:end])
		s = s[end:]
	}
	sb.WriteString(strings.ReplaceAll(s, "|", `\|`))
	return sb.String()
}

// shortcodeEnd は s[start:] で始まるショートコードの呼び出しの終わり（>}} の次の位置）を返す。閉じていなければ -1 を返す。
// 引数の値（"…" と `…`。quoteShortcodeParam の出力）の中の >}} は終わりと見なさない
func shortcodeEnd(s string, start int) int {
	for i := start + len("{{<"); i < len(s); i++ {
		switch s[i] {
		case '"':
			for i++; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' {
					i++
				}
			}
		case '`':
			for i++; i < len(s) && s[i] != '`'; i++ {
			}
		case '>':
			if strings.HasPrefix(s[i:], ">}}") {
				return i + len(">}}")
			}
		}
	}
	return -1
}

// renderCellBlock はセル内の1ブロック要素を改行なしの文字列に変換する
func (r *adfRenderer) renderCellBlock(node ADFNode) string {
	switch node.Type {
	case "paragraph":
		return r.renderInlineNodes(node.Content)
	case "bulletList", "orderedList":
		return r.renderCellListHTML(node)
	case "blockquote":
		return "<blockquote>" + r.renderCellChildren(node.Content) + "</blockquote>"
	case "codeBlock":
		var sb strings.Builder
		for _, child := range node.Content {
			if child.Type == "text" {
				sb.WriteString(child.Text)
			}
		}
		code := html.EscapeString(sb.String())
		return "<code>" + strings.ReplaceAll(code, "\n", "<br>") + "</code>"
	case "taskList":
		var sb strings.Builder
		sb.WriteString("<ul>")
		for _, item := range node.Content {
			if item.Type != "taskItem" {
				continue
			}
			check := "☐ "
			if item.Attrs != nil {
				if s, ok := item.Attrs["state"].(string); ok && s == "DONE" {
					check = "☑ "
				}
			}
			sb.WriteString("<li>" + check + r.renderInlineNodes(item.Content) + "</li>")
		}
		sb.WriteString("</ul>")
		return sb.String()
	case "panel", "expand", "nestedExpand":
		return r.renderCellChildren(node.Content)
	case "extension":
		if s, ok := r.renderNestedTableHTML(node); ok {
			return s
		}
		return strings.TrimSpace(r.renderNode(node, ""))
	default:
		// 未知のブロック要素は通常変換の結果を採用（改行は renderCellContent が <br> 化する）
		return strings.TrimSpace(r.renderNode(node, ""))
	}
}

// renderCellChildren は子ブロック要素群を <br> 区切りで結合する
func (r *adfRenderer) renderCellChildren(nodes []ADFNode) string {
	var parts []string
	for _, child := range nodes {
		if s := r.renderCellBlock(child); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "<br>")
}

// renderCellListHTML は bulletList / orderedList をセル内 HTML リストに変換する
func (r *adfRenderer) renderCellListHTML(node ADFNode) string {
	tag := "ul"
	if node.Type == "orderedList" {
		tag = "ol"
	}
	var sb strings.Builder
	sb.WriteString("<" + tag + ">")
	for _, item := range node.Content {
		if item.Type != "listItem" {
			continue
		}
		sb.WriteString("<li>")
		for _, child := range item.Content {
			switch child.Type {
			case "paragraph":
				sb.WriteString(r.renderInlineNodes(child.Content))
			case "bulletList", "orderedList":
				sb.WriteString(r.renderCellListHTML(child))
			}
		}
		sb.WriteString("</li>")
	}
	sb.WriteString("</" + tag + ">")
	return sb.String()
}

func (r *adfRenderer) renderPanel(node ADFNode) string {
	panelType := "info"
	if node.Attrs != nil {
		if pt, ok := node.Attrs["panelType"].(string); ok {
			panelType = pt
		}
	}
	alertType := "NOTE"
	switch panelType {
	case "note":
		alertType = "WARNING"
	case "warning", "error":
		alertType = "CAUTION"
	case "success":
		alertType = "TIP"
	}
	inner := r.renderBlockChildren(node.Content, "")
	var sb strings.Builder
	sb.WriteString("> [!" + alertType + "]\n")
	for line := range strings.SplitSeq(inner, "\n") {
		if line == "" {
			sb.WriteString(">\n")
		} else {
			sb.WriteString("> " + line + "\n")
		}
	}
	return strings.TrimRight(sb.String(), "\n")
}

// renderTaskList はタスクリストを変換する。入れ子の taskList はインデントを深くして再帰する
func (r *adfRenderer) renderTaskList(node ADFNode, indent string) string {
	var lines []string
	for _, item := range node.Content {
		switch item.Type {
		case "taskItem":
			state := ""
			if item.Attrs != nil {
				if s, ok := item.Attrs["state"].(string); ok {
					state = s
				}
			}
			check := "- [ ] "
			if state == "DONE" {
				check = "- [x] "
			}
			lines = append(lines, indent+check+r.renderInlineNodes(item.Content))
		case "taskList":
			lines = append(lines, r.renderTaskList(item, indent+"  "))
		}
	}
	return strings.Join(lines, "\n")
}

func (r *adfRenderer) renderDecisionList(node ADFNode) string {
	var lines []string
	for _, item := range node.Content {
		if item.Type == "decisionItem" {
			lines = append(lines, "- "+r.renderInlineNodes(item.Content))
		}
	}
	return strings.Join(lines, "\n")
}

func (r *adfRenderer) renderExpand(node ADFNode) string {
	title := "詳細"
	if node.Attrs != nil {
		if ttl, ok := node.Attrs["title"].(string); ok && ttl != "" {
			title = ttl
		}
	}
	inner := r.renderBlockChildren(node.Content, "")
	return "<details><summary>" + title + "</summary>\n\n" + inner + "\n\n</details>"
}

func (r *adfRenderer) renderStatus(node ADFNode) string {
	color := ""
	text := "STATUS"
	if node.Attrs != nil {
		if c, ok := node.Attrs["color"].(string); ok {
			color = c
		}
		if t, ok := node.Attrs["text"].(string); ok && t != "" {
			text = t
		}
	}
	bg, fg := statusColors(color)
	escapedText := html.EscapeString(text)
	return fmt.Sprintf(
		`<span style="display: inline-block; padding: 1px 6px; border-radius: 3px; font-size: 0.85em; font-weight: 600; background-color: %s; color: %s">%s</span>`,
		bg, fg, escapedText,
	)
}

// statusColors はConfluenceのstatusマクロのlozenge配色（subtleカラー）を返す
func statusColors(color string) (bg, fg string) {
	switch strings.ToLower(color) {
	case "purple":
		return "#eae6ff", "#403294"
	case "blue":
		return "#deebff", "#0747a6"
	case "red":
		return "#ffebe6", "#bf2600"
	case "yellow":
		return "#fff0b3", "#172b4d"
	case "green":
		return "#e3fcef", "#006644"
	default:
		// "neutral" および未知・空の色は neutral 配色にフォールバック
		return "#dfe1e6", "#42526e"
	}
}

// renderMention はメンションを、テーマの .mention で表示する span にする。
// 表示名（attrs.text）が空なら、accountId（attrs.id）から表示名を引く
func (r *adfRenderer) renderMention(node ADFNode) string {
	text, id := "", ""
	if node.Attrs != nil {
		text, _ = node.Attrs["text"].(string)
		id, _ = node.Attrs["id"].(string)
	}
	if strings.TrimPrefix(strings.TrimSpace(text), "@") == "" {
		if id == "" {
			return ""
		}
		text = id
		if r.userName != nil {
			if name := r.userName(id); name != "" {
				text = name
			}
		}
	}
	return mentionHTML(strings.TrimSpace(text))
}

func (r *adfRenderer) renderEmoji(node ADFNode) string {
	if node.Attrs == nil {
		return ""
	}
	if s, ok := node.Attrs["text"].(string); ok && s != "" {
		return s
	}
	if s, ok := node.Attrs["shortName"].(string); ok {
		return s
	}
	return ""
}

func (r *adfRenderer) renderDate(node ADFNode) string {
	if node.Attrs == nil {
		return ""
	}
	ts, ok := node.Attrs["timestamp"].(string)
	if !ok {
		return ""
	}
	ms, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return ts
	}
	t := time.UnixMilli(ms).UTC()
	return t.Format("2006-01-02")
}

func (r *adfRenderer) renderMediaContainer(node ADFNode) string {
	var parts []string
	for _, child := range node.Content {
		if child.Type == "media" {
			parts = append(parts, r.renderMedia(child))
		}
	}
	return strings.Join(parts, "\n")
}

func (r *adfRenderer) renderMedia(node ADFNode) string {
	if node.Attrs == nil {
		return ""
	}
	alt := ""
	if a, ok := node.Attrs["alt"].(string); ok {
		alt = escapeLinkText(a)
	}
	mediaType, _ := node.Attrs["type"].(string)
	switch mediaType {
	case "external":
		u, _ := node.Attrs["url"].(string)
		return "![" + alt + "](" + u + ")"
	case "file":
		id, _ := node.Attrs["id"].(string)
		filename := "attachment-" + id
		if r.attachmentMap != nil {
			if f, ok := r.attachmentMap[id]; ok {
				filename = f
			}
		}
		// 添付はダウンロード時の保存名（サニタイズ後）で置かれるので、リンク先もそれに合わせる
		return "![" + alt + "](" + markdownLinkDest(sanitizeFilename(filename)) + ")"
	default:
		return ""
	}
}

func (r *adfRenderer) renderMediaInline(node ADFNode) string {
	return r.renderMedia(node)
}

// renderLayoutSection はConfluenceの複数カラムレイアウトを、横並び用の
// div（class="layout-section"）に変換する。実際の横並び・レスポンシブ折り返しは
// テーマ側CSSが担当し、ここでは構造とカラム幅のみを出力する。
func (r *adfRenderer) renderLayoutSection(node ADFNode, indent string) string {
	inner := r.renderBlockChildren(node.Content, indent)
	return "<div class=\"layout-section\">\n\n" + inner + "\n\n</div>"
}

// renderLayoutColumn はレイアウトの1カラムを div（class="layout-column"）に変換する。
// ADFのwidth属性（%）はCSSカスタムプロパティ --col-width としてstyle属性に埋め込み、
// テーマ側CSSの flex-basis で参照する。width未指定時はテーマ側の既定値に委ねる。
func (r *adfRenderer) renderLayoutColumn(node ADFNode, indent string) string {
	inner := r.renderBlockChildren(node.Content, indent)
	style := ""
	if node.Attrs != nil {
		if w, ok := node.Attrs["width"].(float64); ok {
			style = fmt.Sprintf(" style=\"--col-width: %s%%\"", strconv.FormatFloat(w, 'f', -1, 64))
		}
	}
	return "<div class=\"layout-column\"" + style + ">\n\n" + inner + "\n\n</div>"
}

// extensionKey は拡張ノードのマクロ名（extensionKey）を返す
func extensionKey(node ADFNode) string {
	if node.Attrs == nil {
		return ""
	}
	k, _ := node.Attrs["extensionKey"].(string)
	return k
}

func (r *adfRenderer) renderExtension(node ADFNode) string {
	if isDrawioMacro(node) {
		return r.renderDrawio(node)
	}
	switch key := extensionKey(node); key {
	case "toc":
		return "{{< toc >}}"
	case "detailssummary":
		return r.renderPropertiesReport(node)
	case "children":
		return r.renderChildren(node)
	case "roadmap":
		return r.renderRoadmap(node)
	default:
		return "<!-- macro: " + key + " -->"
	}
}

func (r *adfRenderer) renderBodiedExtension(node ADFNode) string {
	if extensionKey(node) == "details" {
		r.collectPageProperties(node.Content)
	}
	if len(node.Content) > 0 {
		return r.renderBlockChildren(node.Content, "")
	}
	return r.renderExtension(node)
}

func (r *adfRenderer) renderCard(node ADFNode) string {
	u := ""
	if node.Attrs != nil {
		if v, ok := node.Attrs["url"].(string); ok {
			u = convertInternalURL(v)
		}
	}
	return "[" + u + "](" + u + ")"
}

func (r *adfRenderer) renderEmbedCard(node ADFNode) string {
	u := ""
	if node.Attrs != nil {
		if v, ok := node.Attrs["url"].(string); ok {
			u = v
		}
	}
	return "<!-- embed: " + u + " -->"
}

// renderNestedTableHTML は nested-table 拡張ノードをセル内 <table> HTML に変換する。
// nested-table 以外の拡張・parameters.adf の欠落・パース失敗時は false を返す
// （呼び出し側が通常の extension 処理にフォールバックする）。
func (r *adfRenderer) renderNestedTableHTML(node ADFNode) (string, bool) {
	if node.Attrs == nil {
		return "", false
	}
	if k, _ := node.Attrs["extensionKey"].(string); k != "nested-table" {
		return "", false
	}
	params, _ := node.Attrs["parameters"].(map[string]any)
	if params == nil {
		return "", false
	}
	adfStr, _ := params["adf"].(string)
	if adfStr == "" {
		return "", false
	}
	var doc ADFNode
	if err := json.Unmarshal([]byte(adfStr), &doc); err != nil {
		return "", false
	}
	var table *ADFNode
	if doc.Type == "table" {
		table = &doc
	} else {
		for i := range doc.Content {
			if doc.Content[i].Type == "table" {
				table = &doc.Content[i]
				break
			}
		}
	}
	if table == nil {
		return "", false
	}
	return r.renderTableInlineHTML(*table), true
}

// renderTableRowHTML は tableRow ノードを1行の <tr> HTML に変換する
func (r *adfRenderer) renderTableRowHTML(row ADFNode) string {
	var sb strings.Builder
	sb.WriteString("<tr>")
	for _, cell := range row.Content {
		var tag string
		switch cell.Type {
		case "tableHeader":
			tag = "th"
		case "tableCell":
			tag = "td"
		default:
			continue
		}
		attrs := ""
		if cs := intAttr(cell, "colspan", 1); cs > 1 {
			attrs += fmt.Sprintf(` colspan="%d"`, cs)
		}
		if rs := intAttr(cell, "rowspan", 1); rs > 1 {
			attrs += fmt.Sprintf(` rowspan="%d"`, rs)
		}
		sb.WriteString("<" + tag + attrs + ">" + r.renderCellChildren(cell.Content) + "</" + tag + ">")
	}
	sb.WriteString("</tr>")
	return sb.String()
}

// renderTableInlineHTML は table ノードを1行の <table> HTML に変換する。
// GFM セル内はインライン文脈のため、結合は HTML の colspan/rowspan 属性でそのまま保持できる。
// ヘッダー行は <thead>、それ以外は <tbody> で明示的に囲む必要がある。
// これを省略すると、ブラウザが全 <tr> を1つの暗黙 <tbody> にまとめてしまい、
// ゼブラストライプ用CSS（tr:nth-child(2n) 等）がヘッダー行を数に含めてしまうため、
// データ行の縞模様がヘッダー行1つ分ずれて誤って着色される。
func (r *adfRenderer) renderTableInlineHTML(node ADFNode) string {
	rows := make([]ADFNode, 0, len(node.Content))
	for _, row := range node.Content {
		if row.Type == "tableRow" {
			rows = append(rows, row)
		}
	}

	hasHeader := false
	if len(rows) > 0 {
		for _, cell := range rows[0].Content {
			if cell.Type == "tableHeader" {
				hasHeader = true
				break
			}
		}
	}

	var sb strings.Builder
	sb.WriteString("<table>")
	if hasHeader {
		sb.WriteString("<thead>" + r.renderTableRowHTML(rows[0]) + "</thead>")
		rows = rows[1:]
	}
	if len(rows) > 0 {
		sb.WriteString("<tbody>")
		for _, row := range rows {
			sb.WriteString(r.renderTableRowHTML(row))
		}
		sb.WriteString("</tbody>")
	}
	sb.WriteString("</table>")
	return sb.String()
}
