package main

import (
	"strings"
	"testing"
)

// adfMarked は marks（ADF のマーク名。textColor は "color:#xxxxxx"）を持つテキストノードの JSON を返す
func adfMarked(text string, marks ...string) string {
	var ms []string
	for _, m := range marks {
		if c, ok := strings.CutPrefix(m, "color:"); ok {
			ms = append(ms, `{"type":"textColor","attrs":{"color":"`+c+`"}}`)
			continue
		}
		if h, ok := strings.CutPrefix(m, "link:"); ok {
			ms = append(ms, `{"type":"link","attrs":{"href":"`+h+`"}}`)
			continue
		}
		ms = append(ms, `{"type":"`+m+`"}`)
	}
	return `{"type":"text","text":"` + text + `","marks":[` + strings.Join(ms, ",") + `]}`
}

func adfPara(nodes ...string) string {
	return adfDoc(`{"type":"paragraph","content":[` + strings.Join(nodes, ",") + `]}`)
}

// 強調が CommonMark の規則で成立する位置では区切りを、成立しない位置では HTML タグを出す
func TestConvertADF_EmphasisFlanking(t *testing.T) {
	const nbsp = " "
	tests := []struct {
		name string
		adf  string
		want string
	}{
		{
			// 「ドキュメントの作成を始める」の冒頭の段落。NBSP だけの太字には区切りを付けず、末尾の NBSP は区切りの外に出す
			name: "NBSP だけの太字と NBSP で終わる太字",
			adf: adfPara(
				`{"type":"emoji","attrs":{"text":"👋"}}`,
				adfMarked(nbsp, "strong"),
				`{"type":"mention","attrs":{"text":"@Kenichiro GOZU"}}`,
				adfMarked(" さん、ようこそ!"+nbsp, "strong"),
				adfText("まず"),
			),
			want: "👋" + nbsp + `<span class="mention">@Kenichiro GOZU</span> **さん、ようこそ!**` + nbsp + "まず",
		},
		{
			name: "まとまり全体が同じ文字色なら span を区切りの外側に置く",
			adf: adfPara(
				adfText("チームは、"),
				adfMarked("より迅速に", "color:#6554c0", "strong"),
				adfText("し、"),
			),
			want: `チームは、<span style="color: #6554c0">**より迅速に**</span>し、`,
		},
		{
			name: "内側が括弧で外側が文字の太字は HTML タグにする",
			adf:  adfPara(adfText("これは"), adfMarked("「重要」", "strong"), adfText("です")),
			want: "これは<strong>「重要」</strong>です",
		},
		{
			name: "内側が括弧で外側が文字の斜体は HTML タグにする",
			adf:  adfPara(adfText("これは"), adfMarked("(注意)", "em"), adfText("です")),
			want: "これは<em>(注意)</em>です",
		},
		{
			name: "内側が括弧で外側が文字の取り消し線は HTML タグにする",
			adf:  adfPara(adfText("これは"), adfMarked("「旧」", "strike"), adfText("です")),
			want: "これは<del>「旧」</del>です",
		},
		{
			name: "内側が括弧でも外側が記号なら区切りのまま",
			adf:  adfPara(adfText("これは、"), adfMarked("「重要」", "strong"), adfText("、です")),
			want: "これは、**「重要」**、です",
		},
		{
			name: "内側が文字なら外側が文字でも区切りのまま",
			adf:  adfPara(adfText("これは"), adfMarked("重要", "strong"), adfText("です")),
			want: "これは**重要**です",
		},
		{
			name: "段落の先頭と末尾は空白として扱う",
			adf:  adfPara(adfMarked("「重要」", "strong")),
			want: "**「重要」**",
		},
		{
			name: "太字と取り消し線の組み合わせは区切りの並びごとに判定する",
			adf:  adfPara(adfText("あ"), adfMarked("x", "strong", "strike"), adfText("い")),
			want: "あ<strong><del>x</del></strong>い",
		},
		{
			name: "隣り合う強調は区切りがつながらないよう後ろを HTML タグにする",
			adf:  adfPara(adfMarked("a", "strong"), adfMarked("b", "strong", "em")),
			want: "**a**<strong><em>b</em></strong>",
		},
		{
			name: "空白だけの斜体と取り消し線には区切りを付けない",
			adf:  adfPara(adfText("a"), adfMarked(nbsp, "em"), adfText("b"), adfMarked(" ", "strike"), adfText("c")),
			want: "a" + nbsp + "b c",
		},
		{
			name: "下線と文字色が付いた NBSP だけの太字には区切りを付けない",
			adf:  adfPara(adfMarked(nbsp, "underline", "color:#0747a6", "strong")),
			want: `<u><span style="color: #0747a6">` + nbsp + `</span></u>`,
		},
		{
			name: "リンクの太字は区切りをリンクの内側に置く",
			adf:  adfPara(adfText("これは"), adfMarked("「資料」", "link:https://example.com", "strong"), adfText("です")),
			want: "これは[**「資料」**](https://example.com)です",
		},
		{
			name: "下線の太字は区切りを u タグの内側に置く",
			adf:  adfPara(adfText("これは"), adfMarked("「下線」", "strong", "underline"), adfText("です")),
			want: "これは<u>**「下線」**</u>です",
		},
		{
			name: "メンションは前後の文字にかかわらず span にする",
			adf:  adfPara(adfText("こんにちは"), `{"type":"mention","attrs":{"text":"@Ken"}}`, adfText("さん")),
			want: `こんにちは<span class="mention">@Ken</span>さん`,
		},
		{
			name: "メンションの直後の太字は、span の閉じタグの記号を前の文字として判定する",
			adf:  adfPara(`{"type":"mention","attrs":{"text":"@Ken"}}`, adfMarked("「x」", "strong"), adfText("、")),
			want: `<span class="mention">@Ken</span>**「x」**、`,
		},
		{
			name: "表示名が空のメンションは何も出さない",
			adf:  adfPara(adfText("a"), `{"type":"mention","attrs":{"text":""}}`, adfText("b")),
			want: "ab",
		},
		{
			name: "まとまりの中で文字色が混ざり、端が span なら HTML タグにする",
			adf:  adfPara(adfText("あ"), adfMarked("赤", "color:#ff0000", "strong"), adfMarked("黒", "strong"), adfText("い")),
			want: `あ<strong><span style="color: #ff0000">赤</span>黒</strong>い`,
		},
		{
			name: "不正な文字色は span にせず、区切りで判定する",
			adf:  adfPara(adfText("あ"), adfMarked("x", "color:red", "strong"), adfText("い")),
			want: "あ**x**い",
		},
		{
			name: "改行の前後は空白として扱う",
			adf:  adfPara(adfText("あ"), `{"type":"hardBreak"}`, adfMarked("「x」", "strong"), `{"type":"hardBreak"}`, adfText("い")),
			want: "あ\n**「x」**\nい",
		},
		{
			name: "強調の直後に別の強調があるときは記号が続くとして判定する",
			adf:  adfPara(adfText("あ"), adfMarked("「x」", "strong"), adfMarked("y", "em"), adfText("い")),
			want: "あ<strong>「x」</strong>*y*い",
		},
		{
			name: "取り消し線の後ろに斜体と取り消し線が続く",
			adf:  adfPara(adfMarked("a", "strike"), adfMarked("b", "strike", "em")),
			want: "~~a~~*~~b~~*",
		},
		{
			name: "インラインコードの太字は HTML タグで囲む",
			adf:  adfPara(adfText("これは"), adfMarked("x", "code", "strong"), adfText("です")),
			want: "これは<strong>`x`</strong>です",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := convertADF(tt.adf, nil)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

// インラインコードは、中のバッククォートより長いバッククォートで囲む
func TestConvertADF_CodeSpanBackticks(t *testing.T) {
	tests := []struct {
		text string
		want string
	}{
		{"a", "`a`"},
		{"a`b", "``a`b``"},
		{"a``b", "```a``b```"},
		{"`x`", "`` `x` ``"},
		{"`", "`` ` ``"},
		{" a ", "`  a  `"},
		{"  ", "`  `"},
	}
	for _, tt := range tests {
		t.Run(tt.text, func(t *testing.T) {
			got, err := convertADF(adfPara(adfMarked(tt.text, "code")), nil)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// storage format でも、中身の両端が記号の強調は HTML タグにする
func TestConvert_EmphasisFlanking(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"太字の内側が括弧", `<p>これは<strong>「重要」</strong>です</p>`, "これは<strong>「重要」</strong>です"},
		{"b タグ", `<p>これは<b>(注)</b>です</p>`, "これは<strong>(注)</strong>です"},
		{"斜体の内側が括弧", `<p>これは<em>「重要」</em>です</p>`, "これは<em>「重要」</em>です"},
		{"取り消し線の内側が括弧", `<p>これは<del>「旧」</del>です</p>`, "これは<del>「旧」</del>です"},
		{"s タグ", `<p>これは<s>「旧」</s>です</p>`, "これは<del>「旧」</del>です"},
		{"末尾の空白は外に出す", `<p>a<strong>「x」 </strong>b</p>`, "a<strong>「x」</strong> b"},
		{"内側が文字なら区切りのまま", `<p>これは<strong>重要</strong>です</p>`, "これは**重要**です"},
		{"NBSP は区切りの外", `<p>a<strong>x&nbsp;</strong>b</p>`, "a**x** b"},
		{"入れ子で内側が括弧", `<p>あ<strong><em>「x」</em></strong>い</p>`, "あ<strong>*「x」*</strong>い"},
		{"入れ子で内側が文字なら区切りのまま", `<p>あ<strong><em>x</em></strong>い</p>`, "あ***x***い"},
		{"外側が空白なら記号で終わっても区切りのまま", `<p>a <strong>注意:</strong> b</p>`, "a **注意:** b"},
		{"外側が記号なら区切りのまま", `<p>これは、<strong>「重要」</strong>、です</p>`, "これは、**「重要」**、です"},
		{"u の中は u の外側の文字で判定する", `<p>あ<u><strong>「x」</strong></u>い</p>`, "あ<strong>「x」</strong>い"},
		{"span の中は span の外側の文字で判定する", `<p>あ<span style="color: red"><strong>「x」</strong></span>い</p>`, "あ<strong>「x」</strong>い"},
		{"リンクの中は区切りのまま", `<p>あ<a href="http://x"><strong>「x」</strong></a>い</p>`, "あ[**「x」**](http://x)い"},
		{"改行の後は空白として扱う", `<p>あ<br/><strong>「x」</strong>、</p>`, "あ  \n**「x」**、"},
		{"メンションの直後の太字は span の閉じタグの記号で判定する", `<p><ac:link><ri:user ri:account-id="zzz"/></ac:link><strong>「x」</strong>、</p>`, `<span class="mention">@zzz</span>**「x」**、`},
		{"メンションの直前の太字は span の開きタグの記号で判定する", `<p>、<strong>「x」</strong><ac:link><ri:user ri:account-id="zzz"/></ac:link></p>`, `、**「x」**<span class="mention">@zzz</span>`},
		{"エスケープした記号で終わる", `<p>a<strong>x*</strong>b</p>`, "a<strong>x\\*</strong>b"},
		{"NBSP だけの太字", `<p>a<strong>&nbsp;</strong>b</p>`, "a\u00a0b"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := newTestConverter().Convert(tt.in)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

func TestDelimitersHold(t *testing.T) {
	tests := []struct {
		name  string
		prev  rune
		open  string
		core  string
		close string
		next  rune
		want  bool
	}{
		{"文字に挟まれた文字", 'あ', "**", "重要", "**", 'い', true},
		{"文字に挟まれた括弧", 'は', "**", "「重要」", "**", 'で', false},
		{"記号に挟まれた括弧", '、', "**", "「重要」", "**", '、', true},
		{"空白に挟まれた括弧", ' ', "**", "「重要」", "**", ' ', true},
		{"タグの後ろの文字", '>', "**", "迅速", "**", 'し', true},
		{"中身がタグで外側が文字", '、', "**", "<span>迅速</span>", "**", 'し', false},
		{"中身が NBSP で終わる", ' ', "**", "a ", "**", 'b', false},
		// 絵文字（記号の S カテゴリー）は CommonMark の版で扱いが異なるので、どちらでも成立するときだけ true
		{"絵文字と括弧", '👋', "**", "「x」", "**", ' ', false},
		{"空の中身", ' ', "**", "", "**", ' ', false},
		// ¥ は S カテゴリーで、P だけの定義では記号でない。0.31 の定義でだけ成立しないので false
		{"円記号で終わる中身", ' ', "**", "x¥", "**", 'い', false},
		{"円記号の後ろの文字", '¥', "**", "x", "**", ' ', true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := delimitersHold(tt.prev, tt.open, tt.core, tt.close, tt.next); got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}
