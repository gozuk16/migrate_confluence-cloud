package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// UserInfo は本文・コメント・作成者の表示に使うユーザーの情報。
// メールアドレスは Gravatar の確認にだけ使い、ここには持たない（ログやファイルに出さないため）
type UserInfo struct {
	Name       string // 表示名。解決できないときは accountId
	AvatarURL  string // Gravatar の画像の URL（ダウンロードせず、そのまま表示する）
	AvatarData []byte // Confluence からダウンロードしたアバターの画像（Gravatar に無いとき）
	AvatarExt  string // AvatarData の拡張子（".png" など）
}

// avatarFilePrefix は、ダウンロードしたアバターをページのフォルダに置くときのファイル名の先頭
const avatarFilePrefix = "avatar-"

// avatarFileRe は avatarFileName が付ける名前に一致する。使わなくなったアバターを消すとき、ほかのファイルを消さないために使う
var avatarFileRe = regexp.MustCompile(`^avatar-[0-9a-f]{12}\.(png|jpg|gif|webp)$`)

// avatarFileName は、ダウンロードしたアバターをページのフォルダに置くときのファイル名を返す。
// accountId には `:` が含まれるので、そのままファイル名にせずハッシュにする
func avatarFileName(accountID, ext string) string {
	sum := sha256.Sum256([]byte(accountID))
	return avatarFilePrefix + hex.EncodeToString(sum[:])[:12] + ext
}

// pageUser はページに表示するユーザー（作成者・コメントの投稿者）を解決する。
// 表示名と、テーマに渡すアバター（Gravatar の URL か、ページのフォルダに置く画像のファイル名）を返す。
// 画像をページのフォルダに置くときは files に追加する（同じ画像は 1 回だけ）
func (w *MDWriter) pageUser(accountID string, files *[]PageFile) (name, icon string) {
	if accountID == "" || w.resolveUser == nil {
		return accountID, ""
	}
	u := w.resolveUser(accountID)
	if u.AvatarURL != "" {
		return u.Name, u.AvatarURL
	}
	if len(u.AvatarData) == 0 {
		return u.Name, ""
	}
	icon = avatarFileName(accountID, u.AvatarExt)
	for _, f := range *files {
		if f.Name == icon {
			return u.Name, icon
		}
	}
	*files = append(*files, PageFile{Name: icon, Data: u.AvatarData})
	return u.Name, icon
}

// pageCreatorID はページの作成者の accountId を返す。
// 作成者（authorId）が無いとき（以前に保存した中間データから変換するときなど）は、最終更新者（version.authorId）を使う
func pageCreatorID(page *Page) string {
	if page.AuthorID != "" {
		return page.AuthorID
	}
	return page.Version.AuthorID
}

// shortcodeParam は文字列を、ショートコードの引数の値（バッククォートで囲む raw 文字列）にする。
// "…" で囲むと、Hugo は \" を引用符のエスケープとして扱う一方 \\ は解釈しないので、
// 末尾が \ の値（name="A\"）で閉じの引用符が消え、サイト全体のビルドが失敗する。
// raw 文字列は \ も " もそのまま表示する。値の中のバッククォートと改行は表せないので、' と空白にする
func shortcodeParam(s string) string {
	return "`" + strings.NewReplacer("`", "'", "\r", " ", "\n", " ").Replace(s) + "`"
}

// gravatarBaseURL は Gravatar のアバターの URL の先頭（テストで差し替える）
var gravatarBaseURL = "https://gravatar.com/avatar/"

// gravatarSize は Gravatar に要求する画像の大きさ（表示は 24px。高解像度の画面のため 2 倍にする）
const gravatarSize = 48

// gravatarHash は Gravatar のハッシュ（前後の空白を除いて小文字にしたメールアドレスの SHA-256）を返す
func gravatarHash(email string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(email))))
	return hex.EncodeToString(sum[:])
}

// userAPIResponse は /wiki/rest/api/user の応答のうち使う項目
type userAPIResponse struct {
	DisplayName    string `json:"displayName"`
	Email          string `json:"email"` // プライバシー設定によっては空
	ProfilePicture struct {
		Path string `json:"path"`
	} `json:"profilePicture"`
}

// GetUser は accountId からユーザーの表示名とアバターを取得する。結果はキャッシュする。
// アバターは次の順で決める。
//  1. メールアドレスを取得でき、Gravatar にアイコンがあれば（d=404 で確かめる）、Gravatar の URL
//  2. Confluence のアバター画像（profilePicture）をダウンロードできれば、その画像
//  3. どちらも無ければ空（テーマが名前の頭文字を表示する）
//
// 削除済みユーザーの対応表（deletedUsers）にある accountId は、表示名だけを返す
func (cc *ConfluenceClient) GetUser(accountID string, deletedUsers map[string]string) UserInfo {
	cc.userCache.mu.RLock()
	if u, ok := cc.userCache.users[accountID]; ok {
		cc.userCache.mu.RUnlock()
		return u
	}
	cc.userCache.mu.RUnlock()

	u, ok := cc.fetchUser(accountID, deletedUsers)
	if !ok {
		// API の一時的な失敗（429・5xx など）で、その実行の間ずっと accountId の表示にならないよう、キャッシュしない
		return u
	}

	cc.userCache.mu.Lock()
	cc.userCache.users[accountID] = u
	cc.userCache.mu.Unlock()
	return u
}

// fetchUser はユーザーの情報を取得する。ok は結果をキャッシュしてよいか（API の呼び出しに失敗したときは false）
func (cc *ConfluenceClient) fetchUser(accountID string, deletedUsers map[string]string) (UserInfo, bool) {
	if name, ok := deletedUsers[accountID]; ok {
		return UserInfo{Name: name}, true
	}

	apiURL := fmt.Sprintf("%s/wiki/rest/api/user?accountId=%s", cc.baseURL, url.QueryEscape(accountID))
	body, err := cc.doRequest("GET", apiURL)
	if err != nil {
		slog.Warn("ユーザー情報を取得できませんでした", "accountId", accountID, "error", err)
		return UserInfo{Name: accountID}, false
	}
	var resp userAPIResponse
	if err := json.Unmarshal(body, &resp); err != nil || resp.DisplayName == "" {
		return UserInfo{Name: accountID}, true
	}

	u := UserInfo{Name: resp.DisplayName}
	if resp.Email != "" {
		if avatar, ok := cc.gravatarURL(resp.Email); ok {
			u.AvatarURL = avatar
			return u, true
		}
	} else {
		slog.Info("メールアドレスを取得できないため Gravatar を確かめません", "accountId", accountID)
	}
	if resp.ProfilePicture.Path != "" {
		data, ext, err := cc.downloadAvatar(resp.ProfilePicture.Path)
		if err != nil {
			slog.Warn("Confluence のアバターをダウンロードできませんでした", "accountId", accountID, "error", err)
			return u, true
		}
		u.AvatarData, u.AvatarExt = data, ext
	}
	return u, true
}

// gravatarURL は、メールアドレスに対応する Gravatar のアイコンがあれば、その URL を返す。
// 確かめるときは d=404（アイコンが無ければ 404 を返す）を付けて取得する
func (cc *ConfluenceClient) gravatarURL(email string) (string, bool) {
	base := gravatarBaseURL + gravatarHash(email)
	resp, err := cc.httpClient.Get(fmt.Sprintf("%s?d=404&s=%d", base, gravatarSize))
	if err != nil {
		// url.Error はメールアドレスのハッシュを含む URL を持つので、原因のエラーだけをログに出す
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err
		}
		slog.Warn("Gravatar を確かめられませんでした", "error", err)
		return "", false
	}
	defer closeBody(resp)
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return "", false
	}
	return fmt.Sprintf("%s?s=%d", base, gravatarSize), true
}

// avatarMaxBytes はダウンロードするアバターの上限（これより大きい画像は使わない）
const avatarMaxBytes = 1 << 20

// downloadAvatar は Confluence のアバター（profilePicture.path）をダウンロードし、画像と拡張子を返す
func (cc *ConfluenceClient) downloadAvatar(path string) ([]byte, string, error) {
	req, err := http.NewRequest("GET", cc.baseURL+path, nil)
	if err != nil {
		return nil, "", err
	}
	req.SetBasicAuth(cc.email, cc.apiToken)
	// Confluence のアバターは Gravatar などへリダイレクトされる。
	// Go の HTTP クライアントはポートの違うだけの同じホストへは認証のヘッダーを送り続けるので、
	// ホスト（ポートを含む）が変わるリダイレクトでは、認証のヘッダーを必ず外す
	client := *cc.httpClient
	client.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("リダイレクトが多すぎます")
		}
		if r.URL.Host != via[0].URL.Host {
			r.Header.Del("Authorization")
		}
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer closeBody(resp)
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, avatarMaxBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > avatarMaxBytes {
		return nil, "", fmt.Errorf("画像が大きすぎます（%d バイトを超える）", avatarMaxBytes)
	}
	ext := avatarExt(resp.Header.Get("Content-Type"))
	if ext == "" {
		return nil, "", fmt.Errorf("画像ではありません（Content-Type: %s）", resp.Header.Get("Content-Type"))
	}
	return data, ext, nil
}

// avatarExt は Content-Type からアバターの拡張子を返す（画像でなければ空文字）
func avatarExt(contentType string) string {
	mt, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return ""
	}
	switch mt {
	case "image/png":
		return ".png"
	case "image/jpeg":
		return ".jpg"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	}
	// SVG は使わない（サイトの中でファイルを直接開くと、SVG の中のスクリプトが動くおそれがある）
	return ""
}

func closeBody(resp *http.Response) {
	if err := resp.Body.Close(); err != nil {
		slog.Warn("レスポンスボディのクローズに失敗しました", "error", err)
	}
}
