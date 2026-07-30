package constellation

// C6.2 リポジトリビューの API(worktree / Change と repo 設定)。
// すべて internal/forge の既存関数への 1:1 変換。設定の検証は forge.SetConfigValue に委ねる。

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"

	"constellation/internal/forge"
)

// leasedWorktree は貸与中の worktree(`<repo>/.constellation/worktrees/<branch>`)。
type leasedWorktree struct {
	Dir    string `json:"dir"`
	Branch string `json:"branch"`
	Head   string `json:"head"`
	// Change はそのブランチに対応する Change 参照(あれば)。
	Change string `json:"change,omitempty"`
	Status string `json:"change_status,omitempty"`
}

// changeCounts は Change の状態別件数。
type changeCounts struct {
	Total  int `json:"total"`
	Open   int `json:"open"`
	Merged int `json:"merged"`
	Other  int `json:"other"`
}

// repoResult は `GET /api/repo?name=`。
type repoResult struct {
	Name      string             `json:"name"`
	Path      string             `json:"path"`
	Config    *forge.ForgeConfig `json:"config"`
	Worktrees []leasedWorktree   `json:"worktrees"`
	Changes   changeCounts       `json:"changes"`
	Warning   string             `json:"warning,omitempty"`
}

// repoConfigResult は `GET /api/repo-config?name=`。name / default_branch は表示のみ(編集不可)。
type repoConfigResult struct {
	Name     string             `json:"name"`
	Path     string             `json:"path"`
	Config   *forge.ForgeConfig `json:"config"`
	Levels   []string           `json:"levels"`
	ReadOnly []string           `json:"read_only"`
}

// resolveRepo は config.repos のラベルからリポジトリを引く(未指定で 1 件だけなら暗黙に選ぶ)。
func resolveRepo(cfg Config, name string) (string, string, error) {
	name = strings.TrimSpace(name)
	labels := cfg.RepoLabels()
	if name == "" {
		if len(labels) != 1 {
			return "", "", newError("repo", "name が必要です(config.repos: %s)", strings.Join(labels, " / "))
		}
		name = labels[0]
	}
	path, ok := cfg.RepoPath(name)
	if !ok {
		return "", "", newError("repo", "リポジトリが config.repos にありません: %s", name)
	}
	return name, path, nil
}

// leasedWorktrees は forge が貸与に使う `<repo>/.constellation/worktrees/` 配下だけを拾う
// (主 checkout や利用者が自分で足した worktree は返却対象ではないので出さない)。
func leasedWorktrees(repoPath string, registered []forge.RegisteredWorktree, changes map[string]leasedWorktree) []leasedWorktree {
	result := []leasedWorktree{}
	prefix := comparablePath(filepath.Join(repoPath, ".constellation", "worktrees")) + string(filepath.Separator)
	for _, worktree := range registered {
		if !strings.HasPrefix(comparablePath(worktree.Path)+string(filepath.Separator), prefix) {
			continue
		}
		branch := strings.TrimPrefix(worktree.Branch, "refs/heads/")
		item := leasedWorktree{Dir: worktree.Path, Branch: branch, Head: worktree.HeadSha}
		if change, ok := changes[branch]; ok {
			item.Change, item.Status = change.Change, change.Status
		}
		result = append(result, item)
	}
	return result
}

// comparablePath は Windows の大文字小文字差を吸収した比較用パス(forge の同名処理と同じ規則)。
func comparablePath(path string) string {
	absolute := filepath.Clean(path)
	if runtime.GOOS == "windows" {
		return strings.ToLower(absolute)
	}
	return absolute
}

func (s *server) handleRepo(w http.ResponseWriter, r *http.Request) {
	cfg := s.config()
	label, path, err := resolveRepo(cfg, r.URL.Query().Get("name"))
	if err != nil {
		respondValue(w, nil, err)
		return
	}
	result := repoResult{
		Name: label, Path: path, Worktrees: []leasedWorktree{},
	}
	config, err := forge.LoadConfig(path)
	if err != nil {
		respondValue(w, nil, domainError(err))
		return
	}
	result.Config = config
	metas, err := forge.ListChanges(path)
	if err != nil {
		respondValue(w, nil, domainError(err))
		return
	}
	registered, err := s.registeredWorktrees(path)
	if err != nil {
		registered = []forge.RegisteredWorktree{}
	}
	forgeName := strings.TrimSpace(config.Name)
	if forgeName == "" {
		forgeName = label
	}
	byBranch := make(map[string]leasedWorktree, len(metas))
	for _, change := range metas {
		ref := forgeName + ":" + change.ID
		if _, exists := byBranch[change.Branch]; !exists {
			byBranch[change.Branch] = leasedWorktree{Change: ref, Status: change.Status}
		}
		result.Changes.Total++
		switch change.Status {
		case "open":
			result.Changes.Open++
		case "merged":
			result.Changes.Merged++
		default:
			result.Changes.Other++
		}
	}
	result.Worktrees = leasedWorktrees(path, registered, byBranch)
	respondValue(w, result, nil)
}

func (s *server) handleRepoReturn(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
		Dir  string `json:"dir"`
	}
	if err := decodeBody(r, &body); err != nil {
		badRequest(w, err)
		return
	}
	s.write.Lock()
	defer s.write.Unlock()
	state := s.state()
	_, path, err := resolveRepo(state.cfg, body.Name)
	if err != nil {
		respondValue(w, nil, err)
		return
	}
	if strings.TrimSpace(body.Dir) == "" {
		badRequest(w, newError("serve", "dir が必要です"))
		return
	}
	c, ok := state.tools.forge(path, "return", body.Dir)
	if err := requireTool(c, ok, "forge"); err != nil {
		respondAction(w, "", err)
		return
	}
	output, err := returnLease(path, body.Dir)
	s.refreshAfterMutation(state, err, nil)
	respondAction(w, output, err)
}

func (s *server) handleRepoConfigGet(w http.ResponseWriter, r *http.Request) {
	cfg := s.config()
	label, path, err := resolveRepo(cfg, r.URL.Query().Get("name"))
	if err != nil {
		respondValue(w, nil, err)
		return
	}
	config, err := forge.LoadConfig(path)
	if err != nil {
		respondValue(w, nil, domainError(err))
		return
	}
	respondValue(w, repoConfigResult{
		Name: label, Path: path, Config: config,
		Levels: forge.LEVELS, ReadOnly: []string{"name", "default_branch"},
	}, nil)
}

// handleRepoConfigPut は編集可能キー(verify / collect_exclude / submit_rules)だけを
// forge.SetConfigValue へ渡す。検証は forge 側の既存規則がそのまま効き、不正は 400 で差し戻す。
func (s *server) handleRepoConfigPut(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Verify         *string         `json:"verify"`
		CollectExclude *[]string       `json:"collect_exclude"`
		SubmitRules    *map[string]any `json:"submit_rules"`
	}
	if err := decodeBody(r, &body); err != nil {
		badRequest(w, err)
		return
	}
	s.write.Lock()
	defer s.write.Unlock()
	cfg := s.config()
	label, path, err := resolveRepo(cfg, r.URL.Query().Get("name"))
	if err != nil {
		respondValue(w, nil, err)
		return
	}

	updates := []struct {
		key   string
		value any
		set   bool
	}{
		{"verify", derefString(body.Verify), body.Verify != nil},
		{"collect_exclude", derefStrings(body.CollectExclude), body.CollectExclude != nil},
		{"submit_rules", derefMap(body.SubmitRules), body.SubmitRules != nil},
	}
	var config *forge.ForgeConfig
	for _, update := range updates {
		if !update.set {
			continue
		}
		raw, err := json.Marshal(update.value)
		if err != nil {
			badRequest(w, newError("serve", "%s を JSON にできません", update.key))
			return
		}
		saved, err := forge.SetConfigValue(path, update.key, string(raw))
		if err != nil {
			// forge の設定値検証(キー別)に落ちたものは利用者の入力の誤りなので 400。
			unprocessable(w, domainError(err))
			return
		}
		config = saved
	}
	if config == nil {
		if config, err = forge.LoadConfig(path); err != nil {
			respondValue(w, nil, domainError(err))
			return
		}
	}
	s.refresh() // 保存成功: 投影キャッシュを即時更新する
	respondValue(w, repoConfigResult{
		Name: label, Path: path, Config: config,
		Levels: forge.LEVELS, ReadOnly: []string{"name", "default_branch"},
	}, nil)
}

func derefString(value *string) any {
	if value == nil {
		return nil
	}
	if strings.TrimSpace(*value) == "" {
		return nil // 空文字は「未設定(null)」として扱う
	}
	return *value
}

func derefStrings(value *[]string) any {
	if value == nil {
		return []string{}
	}
	if *value == nil {
		return []string{}
	}
	return *value
}

func derefMap(value *map[string]any) any {
	if value == nil {
		return map[string]any{}
	}
	return *value
}
