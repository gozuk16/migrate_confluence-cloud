package main

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// 強調（太字・斜体・取り消し線）の区切りが、CommonMark の規則で強調として成立するかを判定する。
//
// CommonMark では、区切り（`**` など）の並びは次の条件を満たすときだけ強調の開始・終了になる。
//   - 開始（left-flanking）: 直後が空白でない。かつ、直後が記号でないか、直前が空白か記号
//   - 終了（right-flanking）: 直前が空白でない。かつ、直前が記号でないか、直後が空白か記号
//
// 日本語の文では「これは**「重要」**です」のように、内側の端が括弧で外側が文字になると、
// 区切りが成立せず `**` がそのまま表示される。成立しない位置では HTML タグで強調を出す。

// boundaryRune は段落の先頭・末尾など、区切りの外側に文字が無いことを表す。
// 行頭・行末は CommonMark では空白として扱われる
const boundaryRune = ' '

// isMarkdownSpace は CommonMark の Unicode の空白（NBSP を含む）かを返す
func isMarkdownSpace(r rune) bool {
	return unicode.IsSpace(r) // Zs（NBSP など）を含む
}

// isASCIIPunct は CommonMark の ASCII の記号かを返す
func isASCIIPunct(r rune) bool {
	return r < utf8.RuneSelf && strings.ContainsRune("!\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~", r)
}

// isMarkdownPunct は CommonMark の記号かを返す。
// Unicode の記号（S カテゴリー）を記号に含めるかは CommonMark の版で異なる（0.31 から含める）。
// withSymbols で両方の定義を試し、どちらでも成立するときだけ区切りを使う
func isMarkdownPunct(r rune, withSymbols bool) bool {
	if isASCIIPunct(r) {
		return true
	}
	if r < utf8.RuneSelf {
		return false
	}
	if unicode.IsPunct(r) {
		return true
	}
	return withSymbols && unicode.IsSymbol(r)
}

// isLeftFlanking は区切りの並びが開始になれるかを返す。prev・next は並びの直前・直後の文字
func isLeftFlanking(prev, next rune, withSymbols bool) bool {
	if isMarkdownSpace(next) {
		return false
	}
	if !isMarkdownPunct(next, withSymbols) {
		return true
	}
	return isMarkdownSpace(prev) || isMarkdownPunct(prev, withSymbols)
}

// isRightFlanking は区切りの並びが終了になれるかを返す。prev・next は並びの直前・直後の文字
func isRightFlanking(prev, next rune, withSymbols bool) bool {
	if isMarkdownSpace(prev) {
		return false
	}
	if !isMarkdownPunct(prev, withSymbols) {
		return true
	}
	return isMarkdownSpace(next) || isMarkdownPunct(next, withSymbols)
}

// emphasisKind は強調の種類ごとの区切りと HTML タグ
type emphasisKind struct {
	mark  string // ADF のマーク名
	delim string // Markdown の区切り
	tag   string // HTML タグ名
}

// emphasisKinds は強調の種類。先頭が最も外側になる
var emphasisKinds = []emphasisKind{
	{"strong", "**", "strong"},
	{"em", "*", "em"},
	{"strike", "~~", "del"},
}

// emphasisKindOf はマーク名に対応する強調の種類を返す
func emphasisKindOf(mark string) (emphasisKind, bool) {
	for _, k := range emphasisKinds {
		if k.mark == mark {
			return k, true
		}
	}
	return emphasisKind{}, false
}

// splitSurroundingSpace は text を先頭の空白・中身・末尾の空白に分ける（NBSP も空白とする）
func splitSurroundingSpace(text string) (lead, core, trail string) {
	core = strings.TrimRightFunc(text, isMarkdownSpace)
	trail = text[len(core):]
	trimmed := strings.TrimLeftFunc(core, isMarkdownSpace)
	lead = core[:len(core)-len(trimmed)]
	return lead, trimmed, trail
}

// openDelims は marks（外側から順）の開始の区切りを連結して返す
func openDelims(marks []string) string {
	var sb strings.Builder
	for _, m := range marks {
		k, _ := emphasisKindOf(m)
		sb.WriteString(k.delim)
	}
	return sb.String()
}

// closeDelims は marks（外側から順）の終了の区切りを連結して返す
func closeDelims(marks []string) string {
	var sb strings.Builder
	for i := len(marks) - 1; i >= 0; i-- {
		k, _ := emphasisKindOf(marks[i])
		sb.WriteString(k.delim)
	}
	return sb.String()
}

// wrapHTMLEmphasis は core を marks（外側から順）の HTML タグで囲む
func wrapHTMLEmphasis(core string, marks []string) string {
	var sb strings.Builder
	for _, m := range marks {
		k, _ := emphasisKindOf(m)
		sb.WriteString("<" + k.tag + ">")
	}
	sb.WriteString(core)
	for i := len(marks) - 1; i >= 0; i-- {
		k, _ := emphasisKindOf(marks[i])
		sb.WriteString("</" + k.tag + ">")
	}
	return sb.String()
}

// delimitersHold は prev + open + core + close + next と並べたとき、
// 区切りがすべて強調の開始・終了として成立するかを返す。
// open・close は複数の種類の区切りを連結したもの（`**~~` など）で、同じ文字の並びごとに判定する。
// 記号の定義が CommonMark の版で異なるため、両方の定義で成立するときだけ true を返す
func delimitersHold(prev rune, open, core, close string, next rune) bool {
	if core == "" {
		return false
	}
	first, _ := utf8.DecodeRuneInString(core)
	last, _ := utf8.DecodeLastRuneInString(core)
	for _, withSymbols := range []bool{false, true} {
		if !runsHold(prev, open, first, withSymbols, isLeftFlanking) {
			return false
		}
		if !runsHold(last, close, next, withSymbols, isRightFlanking) {
			return false
		}
	}
	return true
}

// runsHold は delims を同じ文字の並びに分け、それぞれの並びが flanking を満たすかを返す
func runsHold(prev rune, delims string, next rune, withSymbols bool, flanking func(prev, next rune, withSymbols bool) bool) bool {
	runs := splitDelimiterRuns(delims)
	for i := range runs {
		before := prev
		if i > 0 {
			before, _ = utf8.DecodeLastRuneInString(runs[i-1])
		}
		after := next
		if i < len(runs)-1 {
			after, _ = utf8.DecodeRuneInString(runs[i+1])
		}
		if !flanking(before, after, withSymbols) {
			return false
		}
	}
	return true
}

// splitDelimiterRuns は `**~~` を `**`・`~~` のように同じ文字の並びに分ける
func splitDelimiterRuns(delims string) []string {
	var runs []string
	start := 0
	for i := 1; i <= len(delims); i++ {
		if i == len(delims) || delims[i] != delims[start] {
			runs = append(runs, delims[start:i])
			start = i
		}
	}
	return runs
}

// renderEmphasis は core を marks（外側から順）の強調にする。
// prev・next は強調の外側の文字（無いときは boundaryRune）。
// 区切りが成立するなら Markdown の区切りで、成立しないなら HTML タグで囲む
func renderEmphasis(prev rune, core string, marks []string, next rune) string {
	if len(marks) == 0 || core == "" {
		return core
	}
	open, close := openDelims(marks), closeDelims(marks)
	// 外側に同じ文字があると区切りの並びがつながり、意図しない区切りになる（`**a****b**` など）
	joins := prev == rune(open[0]) || next == rune(close[len(close)-1])
	if !joins && delimitersHold(prev, open, core, close, next) {
		return open + core + close
	}
	return wrapHTMLEmphasis(core, marks)
}

// codeSpan は text をインラインコードにする。
// text の中のバッククォートの並びより長いバッククォートで囲み、
// 先頭か末尾がバッククォートのとき、または先頭と末尾の両方が空白のときは、内側に空白を 1 つずつ足す
// （CommonMark は、両端が空白のインラインコードから空白を 1 つずつ取り除く）
func codeSpan(text string) string {
	if text == "" {
		return ""
	}
	longest, cur := 0, 0
	for _, r := range text {
		if r == '`' {
			cur++
			if cur > longest {
				longest = cur
			}
		} else {
			cur = 0
		}
	}
	fence := strings.Repeat("`", longest+1)
	pad := ""
	allSpace := strings.Trim(text, " ") == ""
	if strings.HasPrefix(text, "`") || strings.HasSuffix(text, "`") ||
		(!allSpace && strings.HasPrefix(text, " ") && strings.HasSuffix(text, " ")) {
		pad = " "
	}
	return fence + pad + text + pad + fence
}
