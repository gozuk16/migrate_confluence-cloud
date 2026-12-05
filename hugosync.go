package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/urfave/cli/v3"
)

// defaultHugoContentDir は make sync-and-build が使う Hugo のコンテンツディレクトリ
const defaultHugoContentDir = "hugo-site/content"

// HugoCopySource は、移行の出力先 markdownDir を Hugo のコンテンツディレクトリ hugoContentDir に
// コピーする必要があるかを判定し、コピー元のディレクトリを返す。コピーが要らなければ "" を返す。
//
// 2 つのパスは、相対パスならカレントディレクトリから解決し、シンボリックリンクをたどってから、
// os.SameFile（デバイスと inode）で同じディレクトリかを比べる。パスの文字列では比べないので、
// 大文字小文字を区別しないファイルシステム（macOS の既定）で大文字小文字だけが違うパスも、同じディレクトリと判定する。
//   - 同じディレクトリ: 移行がコンテンツディレクトリに直接書いているので、コピーしない
//   - 出力先がコンテンツディレクトリの中: 出力はすでに Hugo から見えるので、コピーしない
//   - コンテンツディレクトリが出力先の中: コピーすると自分自身の中に複製されるので、エラーにする
//   - それ以外: markdownDir をコピー元として返す
//
// 出力先が存在しないときもエラーにする（移行が出力していない状態でコピーを進めないため）。
func HugoCopySource(markdownDir, hugoContentDir string) (string, error) {
	src, err := resolveDir(markdownDir)
	if err != nil {
		return "", fmt.Errorf("移行の出力先 %q: %w", markdownDir, err)
	}
	dst, err := resolveDir(hugoContentDir)
	if err != nil {
		return "", fmt.Errorf("コンテンツディレクトリ（Hugo） %q: %w", hugoContentDir, err)
	}

	srcInContent, err := isWithin(src, dst)
	if err != nil {
		return "", err
	}
	if srcInContent {
		return "", nil
	}
	contentInSrc, err := isWithin(dst, src)
	if err != nil {
		return "", err
	}
	if contentInSrc {
		return "", fmt.Errorf("コンテンツディレクトリ（Hugo） %q が、移行の出力先 %q の中にあります。出力先を %q かその外のディレクトリにしてください", hugoContentDir, markdownDir, hugoContentDir)
	}
	return markdownDir, nil
}

// resolveDir はディレクトリのパスを、絶対パスにしてシンボリックリンクをたどった実体のパスにする
func resolveDir(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("ディレクトリが見つかりません")
		}
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("ディレクトリではありません")
	}
	return resolved, nil
}

// isWithin は path が base と同じディレクトリか、base の中にあるかを返す（どちらも resolveDir で解決済みのパス）。
// path から親ディレクトリを 1 つずつたどり、各階層が base と同じディレクトリかを os.SameFile で比べる
func isWithin(path, base string) (bool, error) {
	baseInfo, err := os.Stat(base)
	if err != nil {
		return false, err
	}
	for p := path; ; {
		info, err := os.Stat(p)
		if err != nil {
			return false, err
		}
		if os.SameFile(info, baseInfo) {
			return true, nil
		}
		parent := filepath.Dir(p)
		if parent == p {
			return false, nil // ルートまでたどった
		}
		p = parent
	}
}

// hugoCopySourceCommand は、設定ファイルの markdown_dir を Hugo のコンテンツディレクトリにコピーする
// 必要があるかを判定するコマンド。コピーが必要ならコピー元のディレクトリを 1 行で出力し、
// 不要なら何も出力しない。make sync-and-build が使う
func hugoCopySourceCommand() *cli.Command {
	return &cli.Command{
		Name:  "hugo-copy-source",
		Usage: "移行の出力先を Hugo のコンテンツディレクトリにコピーする必要があるかを判定し、コピー元を出力する（不要なら何も出力しない）",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:  "hugo-content",
				Value: defaultHugoContentDir,
				Usage: "Hugo のコンテンツディレクトリ",
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			cfg, err := LoadConfig(cmd.Root().String("config"))
			if err != nil {
				return fmt.Errorf("設定ファイルの読み込みに失敗しました: %w", err)
			}
			src, err := HugoCopySource(cfg.Output.MarkdownDir, cmd.String("hugo-content"))
			if err != nil {
				return err
			}
			if src != "" {
				_, err := fmt.Fprintln(cmd.Root().Writer, src)
				return err
			}
			return nil
		},
	}
}
