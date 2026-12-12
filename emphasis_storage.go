package main

import (
	"bytes"
	"strings"
	"unicode/utf8"

	"github.com/JohannesKaufmann/html-to-markdown/v2/converter"
	"github.com/JohannesKaufmann/html-to-markdown/v2/marker"
	"golang.org/x/net/html"
)

// emphasisHTMLPlugin は storage format の強調（strong・em・del など）のうち、
// 区切り（`**` など）にすると強調として成立しないものを HTML タグで出す。
//
// html-to-markdown は強調を必ず区切りで出すため、「これは<strong>「重要」</strong>です」が
// 「これは**「重要」**です」になり、`**` がそのまま表示される。
// このプラグインは、中身の両端（変換後の Markdown）と、前後の兄弟ノードの文字から、ADF の変換と同じ規則で判定する。
// 区切りが成立するなら html-to-markdown に任せる
type emphasisHTMLPlugin struct{}

func (p *emphasisHTMLPlugin) Name() string { return "emphasis-html" }

func (p *emphasisHTMLPlugin) Init(conv *converter.Converter) error {
	conv.Register.Renderer(renderEmphasisHTML, converter.PriorityEarly)
	return nil
}

// storageEmphasisTag は要素名に対応する HTML タグ名を返す（強調でなければ空文字）
func storageEmphasisTag(n *html.Node) string {
	if n.Type != html.ElementNode {
		return ""
	}
	switch strings.ToLower(n.Data) {
	case "strong", "b":
		return "strong"
	case "em", "i":
		return "em"
	case "del", "s", "strike":
		return "del"
	}
	return ""
}

func renderEmphasisHTML(ctx converter.Context, w converter.Writer, n *html.Node) converter.RenderStatus {
	tag := storageEmphasisTag(n)
	if tag == "" {
		return converter.RenderTryNext
	}
	var buf bytes.Buffer
	ctx.RenderChildNodes(ctx, &buf, n)
	content := buf.String()

	// 子の強調が出した区切り（`<strong><em>x</em></strong>` の `*x*`）は、外側の区切りと一続きの並びになる。
	// 区切りの並びとして判定し、その内側の文字をエスケープの印（\a）を除いて調べる
	_, raw, _ := splitSurroundingSpace(content)
	innerOpen, innerClose, middle := splitChildDelimiters(raw)
	core := strings.ReplaceAll(middle, string(marker.MarkerEscaping), "")
	if core == "" {
		return converter.RenderTryNext
	}
	delim := map[string]string{"strong": "**", "em": "*", "del": "~~"}[tag]
	if delimitersHold(storageNeighborRune(n, true), delim+innerOpen, core, innerClose+delim, storageNeighborRune(n, false)) {
		return converter.RenderTryNext
	}

	lead, inner, trail := splitSurroundingSpace(content)
	_, _ = w.WriteString(lead + "<" + tag + ">" + inner + "</" + tag + ">" + trail)
	return converter.RenderSuccess
}

// splitChildDelimiters は s の先頭と末尾にある区切りの文字（`*` `~`）の並びを分ける。
// エスケープした `*` は直前にエスケープの印があるので、区切りとは見なさない
func splitChildDelimiters(s string) (open, close, middle string) {
	i := 0
	for i < len(s) && (s[i] == '*' || s[i] == '~') {
		i++
	}
	j := len(s)
	for j > i && (s[j-1] == '*' || s[j-1] == '~') && (j-2 < 0 || s[j-2] != byte(marker.MarkerEscaping)) {
		j--
	}
	return s[:i], s[j:], s[i:j]
}

// storageBoundaryTags は、Markdown にしたとき端に記号を出す要素（リンク・コード・強調）とブロックの要素。
// 強調の前後の文字を探すとき、これらの親の端に着いたら探すのをやめる。
// それ以外の要素（span・u・sup など）は html-to-markdown がタグを消して中身だけを出すので、親の兄弟までたどる
var storageBoundaryTags = map[string]bool{
	"a": true, "code": true, "strong": true, "b": true, "em": true, "i": true, "del": true, "s": true, "strike": true,
	"p": true, "div": true, "td": true, "th": true, "tr": true, "table": true, "li": true, "ul": true, "ol": true,
	"blockquote": true, "pre": true, "body": true, "html": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
}

// storageNeighborRune は n の直前（before=true）か直後の文字を、兄弟ノードの文字から求める。
// 兄弟に文字が無く、親が span・u など文字を出さない要素なら、親の兄弟をたどる。
// リンク・コード・強調・ブロックの要素の端に着いたら boundaryRune を返す。
// それらの端が実際に出す文字（`[` や区切り、タグ）は記号なので、CommonMark の判定では空白と同じ結果になる。
// 改行（br）は空白とする。兄弟の要素が Markdown で足す記号（区切りや画像の括弧）は数えないので、
// 外側を文字と見て HTML タグに倒れることはあっても、成立しない区切りを出すことはない
func storageNeighborRune(n *html.Node, before bool) rune {
	for cur := n; cur != nil; cur = cur.Parent {
		for sib := sibling(cur, before); sib != nil; sib = sibling(sib, before) {
			if sib.Type == html.ElementNode && strings.EqualFold(sib.Data, "br") {
				return boundaryRune
			}
			// メンションの span は HTML のまま出すので、隣の文字はタグの記号になる
			if isMentionSpan(sib) {
				if before {
					return '>'
				}
				return '<'
			}
			if text := nodeText(sib); text != "" {
				var r rune
				if before {
					r, _ = utf8.DecodeLastRuneInString(text)
				} else {
					r, _ = utf8.DecodeRuneInString(text)
				}
				return r
			}
		}
		p := cur.Parent
		if p == nil || p.Type != html.ElementNode || storageBoundaryTags[strings.ToLower(p.Data)] {
			return boundaryRune
		}
	}
	return boundaryRune
}

func sibling(n *html.Node, before bool) *html.Node {
	if before {
		return n.PrevSibling
	}
	return n.NextSibling
}

// isMentionSpan は n が mentionPlugin の残すメンションの span かを返す
func isMentionSpan(n *html.Node) bool {
	return n.Type == html.ElementNode && strings.EqualFold(n.Data, "span") && getAttr(n, "class") == "mention"
}
