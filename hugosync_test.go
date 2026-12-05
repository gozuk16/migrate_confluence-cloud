package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/urfave/cli/v3"
)

// TestHugoCopySource は make sync-and-build で Hugo のコンテンツディレクトリにコピーするかの判定のテスト
func TestHugoCopySource(t *testing.T) {
	root := t.TempDir()
	content := filepath.Join(root, "hugo-site", "content")
	output := filepath.Join(root, "output", "markdown")
	for _, d := range []string{content, output, filepath.Join(content, "SCRUM"), filepath.Join(content, "..foo"), filepath.Join(root, "hugo-site", "content-old")} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(root, "file.md")
	if err := os.WriteFile(file, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "content-link")
	if err := os.Symlink(content, link); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name        string
		markdownDir string
		want        string
		errContains string
	}{
		{name: "出力先が別のディレクトリならコピー元にする", markdownDir: output, want: output},
		{name: "出力先が同じディレクトリならコピーしない", markdownDir: content, want: ""},
		{name: "末尾の区切りや . を含む同じディレクトリもコピーしない", markdownDir: content + string(filepath.Separator) + ".", want: ""},
		{name: "シンボリックリンクで同じディレクトリを指すならコピーしない", markdownDir: link, want: ""},
		{name: "出力先がコンテンツディレクトリの中ならコピーしない", markdownDir: filepath.Join(content, "SCRUM"), want: ""},
		{name: "名前が .. で始まるコンテンツの中のディレクトリはコピーしない", markdownDir: filepath.Join(content, "..foo"), want: ""},
		{name: "名前の先頭がコンテンツと同じ隣のディレクトリはコピー元にする", markdownDir: filepath.Join(root, "hugo-site", "content-old"), want: filepath.Join(root, "hugo-site", "content-old")},
		{name: "出力先がファイルだとエラー", markdownDir: file, errContains: "ディレクトリではありません"},
		{name: "コンテンツディレクトリが出力先の中にあるとエラー", markdownDir: filepath.Join(root, "hugo-site"), errContains: "中にあります"},
		{name: "出力先が無いとエラー", markdownDir: filepath.Join(root, "nothing"), errContains: "見つかりません"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := HugoCopySource(tt.markdownDir, content)
			if tt.errContains != "" {
				if err == nil || !strings.Contains(err.Error(), tt.errContains) {
					t.Fatalf("err = %v, want %q を含むエラー", err, tt.errContains)
				}
				return
			}
			if err != nil {
				t.Fatalf("HugoCopySource() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("HugoCopySource() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestHugoCopySource_RelativePaths は相対パスの出力先を、カレントディレクトリから解決することのテスト
// （Makefile はリポジトリのルートで実行し、設定ファイルの markdown_dir もそこからの相対パスで書く）
func TestHugoCopySource_RelativePaths(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"hugo-site/content", "output/markdown"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(root)

	if got, err := HugoCopySource("output/markdown", "hugo-site/content"); err != nil || got != "output/markdown" {
		t.Errorf("output/markdown: got %q, err %v; want コピー元 output/markdown", got, err)
	}
	if got, err := HugoCopySource("hugo-site/content", "hugo-site/content"); err != nil || got != "" {
		t.Errorf("hugo-site/content: got %q, err %v; want コピーしない", got, err)
	}
	if got, err := HugoCopySource("./hugo-site/../hugo-site/content/", "hugo-site/content"); err != nil || got != "" {
		t.Errorf("冗長な書き方の hugo-site/content: got %q, err %v; want コピーしない", got, err)
	}
}

// TestHugoCopySource_MissingContent はコンテンツディレクトリが無いとエラーにすることのテスト
func TestHugoCopySource_MissingContent(t *testing.T) {
	root := t.TempDir()
	if _, err := HugoCopySource(root, filepath.Join(root, "nothing")); err == nil || !strings.Contains(err.Error(), "見つかりません") {
		t.Errorf("err = %v, want 見つかりません", err)
	}
}

// TestHugoCopySource_CaseInsensitive は、大文字小文字を区別しないファイルシステムで、
// 大文字小文字だけが違うパスを同じディレクトリとみなすことのテスト
func TestHugoCopySource_CaseInsensitive(t *testing.T) {
	root := t.TempDir()
	content := filepath.Join(root, "hugo-site", "content")
	if err := os.MkdirAll(filepath.Join(content, "SCRUM"), 0755); err != nil {
		t.Fatal(err)
	}
	upper := filepath.Join(root, "Hugo-Site", "Content")
	if _, err := os.Stat(upper); err != nil {
		t.Skip("大文字小文字を区別するファイルシステムなので省略する")
	}

	if got, err := HugoCopySource(upper, content); err != nil || got != "" {
		t.Errorf("同じディレクトリ: got %q, err %v; want コピーしない", got, err)
	}
	if got, err := HugoCopySource(filepath.Join(upper, "SCRUM"), content); err != nil || got != "" {
		t.Errorf("コンテンツの中: got %q, err %v; want コピーしない", got, err)
	}
	if _, err := HugoCopySource(filepath.Join(root, "Hugo-Site"), content); err == nil {
		t.Error("コンテンツを含むディレクトリなのにエラーにならない")
	}
}

// TestHugoCopySourceCommand は、コマンドが標準出力にコピー元だけを 1 行で出し、
// コピーが不要なら何も出さないことのテスト（Makefile が出力をそのままパスとして使う）
func TestHugoCopySourceCommand(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"hugo-site/content", "output/markdown"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(root)

	tests := []struct {
		name        string
		markdownDir string
		want        string
		wantErr     bool
	}{
		{name: "別のディレクトリ", markdownDir: "output/markdown", want: "output/markdown\n"},
		{name: "同じディレクトリ", markdownDir: "hugo-site/content", want: ""},
		{name: "コンテンツを含むディレクトリ", markdownDir: "hugo-site", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfgPath := filepath.Join(root, "config.toml")
			cfg := fmt.Sprintf("[confluence]\nurl = \"https://example.invalid\"\nemail = \"x@example.invalid\"\napi_token = \"dummy\"\n[output]\nmarkdown_dir = %q\n", tt.markdownDir)
			if err := os.WriteFile(cfgPath, []byte(cfg), 0644); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			app := &cli.Command{
				Name:     "migConfluence",
				Writer:   &out,
				Flags:    []cli.Flag{&cli.StringFlag{Name: "config", Value: "config.toml"}},
				Commands: []*cli.Command{hugoCopySourceCommand()},
			}
			err := app.Run(context.Background(), []string{"migConfluence", "--config", cfgPath, "hugo-copy-source"})
			if tt.wantErr {
				if err == nil {
					t.Fatal("エラーにならない")
				}
				return
			}
			if err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			if out.String() != tt.want {
				t.Errorf("標準出力 = %q, want %q", out.String(), tt.want)
			}
		})
	}
}
