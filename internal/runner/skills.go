package runner

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// skill の起動前ネイティブ配置(I-0025 / design-c2.md §skill の起動前ネイティブ配置)。
//
// `know select` のマニフェストに含まれる kind=skill のエントリを、run を起動する前に
// アダプタが素の機能として読む場所へディレクトリごとコピーする。保管形式=配布形式なので
// 変換はしない(SKILL.md+添付をそのまま置く)。配置した分だけを run 終了時に撤去する。
//
// runner は store をライブラリとして知らない(ソフト依存)。ここでもファイル操作だけで完結させ、
// internal/store は import しない。

// PlacedSkill は runner が配置した skill(撤去の対象)。既存ディレクトリを避けて
// スキップしたものは含まない — 自分が作ったものだけを消すため。
type PlacedSkill struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// skillsDestination はアダプタ規約の配置先(絶対パス)を返す。
// claude: `<workspace>/.claude/skills`、codex: `<workspace>/.agents/skills`、
// command: プロファイルの skills_dir(workspace 相対)が指定されたときだけ。
// 配置先を持たないアダプタでは空文字。
func skillsDestination(profile Profile, workspace string) string {
	switch profile.Adapter {
	case AdapterClaude:
		return filepath.Join(workspace, ".claude", "skills")
	case AdapterCodex:
		return filepath.Join(workspace, ".agents", "skills")
	default:
		relative := profile.skillsDirName()
		if relative == "" {
			return ""
		}
		if filepath.IsAbs(relative) {
			return filepath.Clean(relative)
		}
		return filepath.Join(workspace, relative)
	}
}

// skillEntry は配置対象の 1 件(マニフェストの name と path)。
type skillEntry struct {
	name string
	path string
}

func skillEntries(knowledge *KnowledgeRecord) ([]skillEntry, []string) {
	if knowledge == nil {
		return nil, nil
	}
	var skills []skillEntry
	var warnings []string
	for _, entry := range knowledge.Entries {
		kind, _ := entry.stringField("kind")
		if kind != "skill" {
			continue
		}
		name, _ := entry.stringField("name")
		path, _ := entry.stringField("path")
		if name == "" || path == "" {
			warnings = append(warnings, fmt.Sprintf(
				"skill エントリの name/path が取れません(name=%q path=%q)。配置せずに続行します", name, path))
			continue
		}
		if strings.ContainsAny(name, `/\`) || name == ".." || name == "." {
			warnings = append(warnings, fmt.Sprintf(
				"skill エントリの name(%s)がディレクトリ名として使えません。配置せずに続行します", name))
			continue
		}
		skills = append(skills, skillEntry{name: name, path: path})
	}
	return skills, warnings
}

// placeSkills は kind=skill のエントリを skillsDir へディレクトリごとコピーする。
// 既存の同名ディレクトリは上書きせず警告してスキップする(agent 側で用意した skill を壊さない)。
// 戻り値は「自分が配置したもの」と警告。失敗しても run は止めない(知識はソフト依存)。
func placeSkills(knowledge *KnowledgeRecord, cwd, skillsDir string) ([]PlacedSkill, []string) {
	placed := []PlacedSkill{}
	skills, warnings := skillEntries(knowledge)
	if len(skills) == 0 {
		return placed, warnings
	}
	if skillsDir == "" {
		// 配置先が空になるのは adapter=command で skills_dir を書かなかったときだけ
		// (claude / codex は規約の場所が必ずある)。「指定時のみ配置」= 明示的な opt-out なので
		// ここでは黙って配置しない。`{skills_dir}` を使っている場合だけ adapter 側が警告する。
		return placed, warnings
	}
	storeRoot := resolveStoreRoot(cwd, knowledge.Args)
	if storeRoot == "" {
		return placed, append(warnings, "store の場所を解決できません。skill を配置せずに続行します")
	}
	for _, skill := range skills {
		relative, ok := storeRelativePath(storeRoot, skill.path)
		if !ok {
			warnings = append(warnings, fmt.Sprintf(
				"skill %s の path(%s)が store の外を指しています。配置せずに続行します", skill.name, skill.path))
			continue
		}
		// path はエントリファイル(SKILL.md)を指す。実体は その親ディレクトリ(添付を含む)。
		source := filepath.Dir(filepath.Join(storeRoot, filepath.FromSlash(relative)))
		info, err := os.Stat(source)
		if err != nil || !info.IsDir() {
			warnings = append(warnings, fmt.Sprintf(
				"skill %s の実体(%s)を読めません。配置せずに続行します", skill.name, source))
			continue
		}
		destination := filepath.Join(skillsDir, skill.name)
		if _, err := os.Lstat(destination); err == nil {
			warnings = append(warnings, fmt.Sprintf(
				"skill %s の配置先に既存のディレクトリがあります(%s)。上書きせず配置をスキップします",
				skill.name, destination))
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			warnings = append(warnings, fmt.Sprintf(
				"skill %s の配置先(%s)を確認できません(%v)。配置せずに続行します", skill.name, destination, err))
			continue
		}
		if err := os.MkdirAll(skillsDir, 0o755); err != nil {
			warnings = append(warnings, fmt.Sprintf(
				"skill の配置先(%s)を作れません(%v)。配置せずに続行します", skillsDir, err))
			continue
		}
		if err := copyTree(source, destination); err != nil {
			// 中途半端な配置を残さない(撤去の対象からも外す)。
			_ = os.RemoveAll(destination)
			warnings = append(warnings, fmt.Sprintf(
				"skill %s を配置できません(%v)。配置せずに続行します", skill.name, err))
			continue
		}
		placed = append(placed, PlacedSkill{Name: skill.name, Path: destination})
	}
	return placed, warnings
}

// removePlacedSkills は manifest に記録した配置分だけを消す。
// 既存ディレクトリのためスキップした分は記録されていないので消えない。
func removePlacedSkills(placed []PlacedSkill) {
	for _, skill := range placed {
		if skill.Path == "" {
			continue
		}
		_ = os.RemoveAll(skill.Path)
	}
}

// copyTree はディレクトリを再帰的にコピーする(internal/store/place.go の copyDirectory と同じ規則。
// runner は store を import しないため必要な分だけ持つ)。
func copyTree(source, destination string) error {
	return filepath.WalkDir(source, func(path string, dirEntry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(destination, relative)
		info, err := dirEntry.Info()
		if err != nil {
			return err
		}
		if dirEntry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			linkTarget, err := os.Readlink(path)
			if err != nil {
				return err
			}
			_ = os.Remove(target)
			return os.Symlink(linkTarget, target)
		}
		return copyFileTo(path, target, info.Mode().Perm())
	})
}

func copyFileTo(source, destination string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(destination, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(output, input)
	closeErr := output.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}
