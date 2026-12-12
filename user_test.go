package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// testUsers は accountId ごとのユーザー情報を返す、テスト用のユーザーの解決
func testUsers(users map[string]UserInfo) func(string) UserInfo {
	return func(accountID string) UserInfo {
		if u, ok := users[accountID]; ok {
			return u
		}
		return UserInfo{Name: accountID}
	}
}

func testPage(title string) *Page {
	return &Page{
		ID:    "12345",
		Title: title,
		Body: PageBody{
			AtlasDocFormat: AtlasDocFormat{
				Value:          `{"version":1,"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"本文"}]}]}`,
				Representation: "atlas_doc_format",
			},
		},
		Version: Version{Number: 1, CreatedAt: "2024-01-01T00:00:00.000Z", AuthorID: "editor"},
	}
}

func writeAndRead(t *testing.T, w *MDWriter, dir string, page *Page, comments []Comment) string {
	t.Helper()
	if err := w.WritePage(page, "TEST", "テストスペース", "", nil, comments, nil); err != nil {
		t.Fatalf("WritePage エラー: %v", err)
	}
	content, err := os.ReadFile(filepath.Join(dir, "TEST", sanitizeFilename(page.Title), "index.md"))
	if err != nil {
		t.Fatalf("ファイル読み込みエラー: %v", err)
	}
	return string(content)
}

// コメントは comment ショートコードで、投稿者の表示名・アバター・日時を渡す
func TestMDWriter_WritePage_CommentShortcode(t *testing.T) {
	dir := t.TempDir()
	w := NewMDWriter(dir, NewConverter(nil, nil), testUsers(map[string]UserInfo{
		"user123": {Name: "山田 太郎", AvatarURL: "https://gravatar.com/avatar/abc?s=48"},
		"user456": {Name: `A "quoted" name\`},
	}))
	comments := []Comment{
		{ID: "c1", Body: CommentBody{Storage: Storage{Value: "<p>親コメント</p>"}},
			Version: Version{CreatedAt: "2024-01-02T00:00:00.000Z", AuthorID: "user123"}},
		{ID: "c2", Depth: 1, Body: CommentBody{Storage: Storage{Value: "<p>返信コメント</p>"}},
			Version: Version{CreatedAt: "2024-01-03T00:00:00.000Z", AuthorID: "user456"}},
		{ID: "c3", Depth: 2, Body: CommentBody{Storage: Storage{Value: "<p>投稿者不明</p>"}},
			Version: Version{CreatedAt: "2024-01-04T00:00:00.000Z"}},
	}
	got := writeAndRead(t, w, dir, testPage("コメント付きページ"), comments)

	for _, want := range []string{
		"## コメント\n\n",
		"{{< comment name=`山田 太郎` icon=`https://gravatar.com/avatar/abc?s=48` created=`2024-01-02 00:00:00` >}}\n親コメント\n{{< /comment >}}",
		"{{< comment name=`A \"quoted\" name\\` created=`2024-01-03 00:00:00` depth=\"1\" >}}\n返信コメント\n{{< /comment >}}",
		"{{< comment name=`unknown` created=`2024-01-04 00:00:00` depth=\"2\" >}}",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("出力に %q が含まれていません\n内容: %s", want, got)
		}
	}
	for _, notWant := range []string{"<h3>", "<h4>", "コメント 1", "**投稿者:**", "margin-left"} {
		if strings.Contains(got, notWant) {
			t.Errorf("出力に以前の形式の %q が残っています\n内容: %s", notWant, got)
		}
	}
}

// ページの作成者（authorId）を front matter の author・author_avatar に出す
func TestMDWriter_WritePage_Author(t *testing.T) {
	dir := t.TempDir()
	w := NewMDWriter(dir, NewConverter(nil, nil), testUsers(map[string]UserInfo{
		"creator": {Name: "作成 者", AvatarURL: "https://gravatar.com/avatar/c?s=48"},
		"editor":  {Name: "更新 者"},
	}))
	page := testPage("作成者のページ")
	page.AuthorID = "creator"
	got := writeAndRead(t, w, dir, page, nil)
	if !strings.Contains(got, "author = \"作成 者\"\nauthor_avatar = \"https://gravatar.com/avatar/c?s=48\"\n") {
		t.Errorf("作成者が front matter にありません\n内容: %s", got)
	}

	// 作成者が無い（以前の中間データ）ときは最終更新者を使う。アバターが無ければ author_avatar を出さない
	page = testPage("作成者の無いページ")
	got = writeAndRead(t, w, dir, page, nil)
	if !strings.Contains(got, "author = \"更新 者\"\n") || strings.Contains(got, "author_avatar") {
		t.Errorf("最終更新者が front matter にありません\n内容: %s", got)
	}
}

// ユーザーの解決が無い（nil）ときは、author を出さず、コメントの投稿者は accountId のまま
func TestMDWriter_WritePage_NoResolver(t *testing.T) {
	dir := t.TempDir()
	w := NewMDWriter(dir, NewConverter(nil, nil), nil)
	comments := []Comment{{ID: "c1", Body: CommentBody{Storage: Storage{Value: "<p>x</p>"}},
		Version: Version{CreatedAt: "2024-01-02T00:00:00.000Z", AuthorID: "user123"}}}
	page := testPage("解決なし")
	got := writeAndRead(t, w, dir, page, comments)
	if strings.Contains(got, "author =") {
		t.Errorf("ユーザーの解決が無いのに author があります\n内容: %s", got)
	}
	if !strings.Contains(got, "{{< comment name=`user123` created=") {
		t.Errorf("投稿者が accountId になっていません\n内容: %s", got)
	}
}

// ダウンロードしたアバターはページのフォルダに置き、ファイル名で参照する。同じ人の画像は 1 つだけ置く。
// 再変換で使わなくなったアバターは消す
func TestMDWriter_WritePage_DownloadedAvatar(t *testing.T) {
	dir := t.TempDir()
	users := map[string]UserInfo{
		"557058:abc": {Name: "画像 あり", AvatarData: []byte("PNGDATA"), AvatarExt: ".png"},
	}
	w := NewMDWriter(dir, NewConverter(nil, nil), testUsers(users))
	page := testPage("アバターのページ")
	page.AuthorID = "557058:abc"
	comments := []Comment{{ID: "c1", Body: CommentBody{Storage: Storage{Value: "<p>x</p>"}},
		Version: Version{CreatedAt: "2024-01-02T00:00:00.000Z", AuthorID: "557058:abc"}}}
	got := writeAndRead(t, w, dir, page, comments)

	name := avatarFileName("557058:abc", ".png")
	if strings.ContainsAny(name, ":/") || !strings.HasPrefix(name, avatarFilePrefix) {
		t.Fatalf("ファイル名が不正です: %q", name)
	}
	if !strings.Contains(got, `author_avatar = "`+name+`"`) || !strings.Contains(got, "icon=`"+name+"`") {
		t.Errorf("アバターのファイル名で参照していません\n内容: %s", got)
	}
	pageDir := filepath.Join(dir, "TEST", sanitizeFilename(page.Title))
	data, err := os.ReadFile(filepath.Join(pageDir, name))
	if err != nil || string(data) != "PNGDATA" {
		t.Fatalf("アバターがページのフォルダにありません: %v", err)
	}

	// アバターが Gravatar に変わったら、置いていた画像は消す。
	// この変換器が付けた名前でないファイル（avatar- で始まる添付ファイルなど）は消さない
	other := filepath.Join(pageDir, "avatar-logo.png")
	if err := os.WriteFile(other, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	users["557058:abc"] = UserInfo{Name: "画像 あり", AvatarURL: "https://gravatar.com/avatar/x?s=48"}
	writeAndRead(t, w, dir, page, comments)
	if _, err := os.Stat(filepath.Join(pageDir, name)); !os.IsNotExist(err) {
		t.Errorf("使わなくなったアバターが残っています: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("avatar- で始まるほかのファイルを消しました: %v", err)
	}
}

// 表示名を引けない（accountId のまま）作成者は、front matter に出さない
func TestMDWriter_WritePage_UnresolvedAuthor(t *testing.T) {
	dir := t.TempDir()
	w := NewMDWriter(dir, NewConverter(nil, nil), testUsers(nil))
	page := testPage("作成者を引けないページ")
	page.AuthorID = "712020:zzz"
	if got := writeAndRead(t, w, dir, page, nil); strings.Contains(got, "author") {
		t.Errorf("引けない作成者を出しています\n内容: %s", got)
	}
}

func TestShortcodeParam(t *testing.T) {
	tests := []struct{ in, want string }{
		{"山田 太郎", "`山田 太郎`"},
		{`A\`, "`A\\`"},
		{`a"b`, "`a\"b`"},
		{"a`b", "`a'b`"},
		{"a\r\nb", "`a  b`"},
	}
	for _, tt := range tests {
		if got := shortcodeParam(tt.in); got != tt.want {
			t.Errorf("shortcodeParam(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestAvatarExt(t *testing.T) {
	tests := map[string]string{
		"image/png": ".png", "image/jpeg": ".jpg", "image/jpeg; charset=binary": ".jpg", "image/gif": ".gif",
		"image/webp": ".webp", "image/svg+xml": "", "text/html": "", "": "",
	}
	for ct, want := range tests {
		if got := avatarExt(ct); got != want {
			t.Errorf("avatarExt(%q) = %q, want %q", ct, got, want)
		}
	}
}

// API の呼び出しに失敗したときはキャッシュせず、次の呼び出しで取り直す
func TestConfluenceClient_GetUser_RetriesAfterAPIError(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			http.Error(w, "busy", http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"displayName":"取り直した人"}`))
	}))
	defer srv.Close()
	cc := NewConfluenceClient(srv.URL, "me@example.com", "token")
	if got := cc.GetUser("a", nil).Name; got != "a" {
		t.Errorf("1 回目: got %q", got)
	}
	if got := cc.GetUser("a", nil).Name; got != "取り直した人" {
		t.Errorf("2 回目: got %q（失敗をキャッシュしています）", got)
	}
}

// Confluence のアバターのダウンロード: 大きすぎる画像は使わない。別のホストへのリダイレクトでは認証を送らない
func TestConfluenceClient_DownloadAvatar(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("リダイレクト先に認証のヘッダーを送っています")
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("PNG"))
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/big":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(make([]byte, avatarMaxBytes+1))
		case "/redirect":
			http.Redirect(w, r, other.URL+"/img", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cc := NewConfluenceClient(srv.URL, "me@example.com", "token")

	if _, _, err := cc.downloadAvatar("/big"); err == nil {
		t.Error("大きすぎる画像を受け付けました")
	}
	if _, _, err := cc.downloadAvatar("/missing"); err == nil {
		t.Error("404 を受け付けました")
	}
	data, ext, err := cc.downloadAvatar("/redirect")
	if err != nil || string(data) != "PNG" || ext != ".png" {
		t.Errorf("リダイレクト先の画像を取得できません: %q %q %v", data, ext, err)
	}
}

// メンションは ADF・storage format とも <span class="mention">@名前</span> にする
func TestConvert_Mention(t *testing.T) {
	c := NewConverter(nil, map[string]string{"deleted": "削除 済み"})
	c.SetUserNameResolver(func(id string) string {
		if id == "u1" {
			return "山田 太郎"
		}
		return ""
	})
	adfTests := []struct {
		name, node, want string
	}{
		{"表示名あり", `{"type":"mention","attrs":{"id":"u1","text":"@Kenichiro GOZU"}}`, `<span class="mention">@Kenichiro GOZU</span>`},
		{"表示名が空なら accountId から引く", `{"type":"mention","attrs":{"id":"u1","text":""}}`, `<span class="mention">@山田 太郎</span>`},
		{"@ だけなら accountId から引く", `{"type":"mention","attrs":{"id":"u1","text":"@"}}`, `<span class="mention">@山田 太郎</span>`},
		{"引けなければ削除済みユーザーの対応表", `{"type":"mention","attrs":{"id":"deleted"}}`, `<span class="mention">@削除 済み</span>`},
		{"どこにも無ければ accountId", `{"type":"mention","attrs":{"id":"zzz"}}`, `<span class="mention">@zzz</span>`},
		{"HTML の特殊文字はエスケープする", `{"type":"mention","attrs":{"id":"u2","text":"@<b>&"}}`, `<span class="mention">@&lt;b&gt;&amp;</span>`},
		{"id も表示名も無ければ何も出さない", `{"type":"mention","attrs":{}}`, ``},
	}
	for _, tt := range adfTests {
		t.Run("ADF/"+tt.name, func(t *testing.T) {
			res, err := c.ConvertADFPageWith(adfDoc(`{"type":"paragraph","content":[`+adfText("a")+`,`+tt.node+`,`+adfText("b")+`]}`), adfOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if want := "a" + tt.want + "b"; res.Markdown != want {
				t.Errorf("got %q, want %q", res.Markdown, want)
			}
		})
	}

	storageTests := []struct {
		name, in, want string
	}{
		{"表示名を引く", `<p>a<ac:link><ri:user ri:account-id="u1"/></ac:link>b</p>`, `a<span class="mention">@山田 太郎</span>b`},
		{"削除済みユーザー", `<p>a<ac:link><ri:user ri:account-id="deleted"/></ac:link>b</p>`, `a<span class="mention">@削除 済み</span>b`},
		{"不明なら accountId", `<p>a<ac:link><ri:user ri:account-id="zzz"/></ac:link>b</p>`, `a<span class="mention">@zzz</span>b`},
		{"ほかの span は従来どおり中身だけ", `<p>a<span style="color: red">赤</span>b</p>`, `a赤b`},
	}
	for _, tt := range storageTests {
		t.Run("storage/"+tt.name, func(t *testing.T) {
			got, err := c.Convert(tt.in)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// GetUser のアバターの決め方: Gravatar → Confluence のアバターのダウンロード → 無し
func TestConfluenceClient_GetUser(t *testing.T) {
	var gravatarHits, userHits atomic.Int32
	gravatar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gravatarHits.Add(1)
		if r.URL.Query().Get("d") != "404" {
			t.Errorf("Gravatar の確認に d=404 が付いていません: %s", r.URL)
		}
		if strings.HasSuffix(r.URL.Path, "/"+gravatarHash("has@example.com")) {
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte("JPG"))
			return
		}
		http.NotFound(w, r)
	}))
	defer gravatar.Close()
	old := gravatarBaseURL
	gravatarBaseURL = gravatar.URL + "/avatar/"
	defer func() { gravatarBaseURL = old }()

	confluence := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/wiki/rest/api/user":
			userHits.Add(1)
			switch r.URL.Query().Get("accountId") {
			case "g":
				_, _ = w.Write([]byte(`{"displayName":"Gravatar あり","email":" Has@Example.com ","profilePicture":{"path":"/wiki/aa-avatar/g"}}`))
			case "c":
				_, _ = w.Write([]byte(`{"displayName":"Confluence の画像","email":"none@example.com","profilePicture":{"path":"/wiki/aa-avatar/c"}}`))
			case "n":
				_, _ = w.Write([]byte(`{"displayName":"メール無し","profilePicture":{"path":"/wiki/aa-avatar/c"}}`))
			case "x":
				_, _ = w.Write([]byte(`{"displayName":"画像を取れない","profilePicture":{"path":"/wiki/aa-avatar/broken"}}`))
			case "svg":
				_, _ = w.Write([]byte(`{"displayName":"SVG","profilePicture":{"path":"/wiki/aa-avatar/svg"}}`))
			default:
				http.NotFound(w, r)
			}
		case "/wiki/aa-avatar/c":
			if _, _, ok := r.BasicAuth(); !ok {
				t.Errorf("Confluence のアバターの取得に認証がありません")
			}
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("PNG"))
		case "/wiki/aa-avatar/svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			_, _ = w.Write([]byte("<svg/>"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer confluence.Close()

	cc := NewConfluenceClient(confluence.URL, "me@example.com", "token")
	tests := []struct {
		id   string
		want UserInfo
	}{
		{"g", UserInfo{Name: "Gravatar あり", AvatarURL: gravatar.URL + "/avatar/" + gravatarHash("has@example.com") + "?s=48"}},
		{"c", UserInfo{Name: "Confluence の画像", AvatarData: []byte("PNG"), AvatarExt: ".png"}},
		{"n", UserInfo{Name: "メール無し", AvatarData: []byte("PNG"), AvatarExt: ".png"}},
		{"x", UserInfo{Name: "画像を取れない"}},
		{"svg", UserInfo{Name: "SVG"}},
		{"unknown", UserInfo{Name: "unknown"}},
		{"deleted", UserInfo{Name: "削除 済み"}},
	}
	for _, tt := range tests {
		t.Run(tt.id, func(t *testing.T) {
			got := cc.GetUser(tt.id, map[string]string{"deleted": "削除 済み"})
			if got.Name != tt.want.Name || got.AvatarURL != tt.want.AvatarURL ||
				string(got.AvatarData) != string(tt.want.AvatarData) || got.AvatarExt != tt.want.AvatarExt {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}

	// 2 回目はキャッシュを使い、API も Gravatar も呼ばない
	u, g := userHits.Load(), gravatarHits.Load()
	cc.GetUser("g", nil)
	if userHits.Load() != u || gravatarHits.Load() != g {
		t.Errorf("キャッシュを使っていません")
	}
}

func TestGravatarHash(t *testing.T) {
	// Gravatar の仕様: 前後の空白を除き小文字にしたメールアドレスの SHA-256
	if gravatarHash(" User@Example.COM ") != gravatarHash("user@example.com") {
		t.Error("大文字小文字・前後の空白を正規化していません")
	}
	if got := gravatarHash("user@example.com"); got != "b4c9a289323b21a01c3e940f150eb9b8c542587f1abfd8f0e1cc1ffc5e475514" {
		t.Errorf("got %s", got)
	}
}
