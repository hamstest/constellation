package constellation

// C6.2 設定編集の API(design-c62 §Phase C-1 / C-2)。
//
// 原則:
//   - 選択肢の語彙はここ(サーバ側)が正本。UI は `GET /api/profile-options` の結果を描くだけ。
//   - 保存は既存の検証を必ず通す(runner.ValidateProfile / cst config の正規化規則)。
//     不正は 400 + 日本語の理由で差し戻し、ファイルには一切書かない。
//   - 保存成功時は投影キャッシュを即時更新する(refresh)。
//   - 正本はファイルのまま(serve は状態を持たない)。

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"constellation/internal/runner"
)

// --- 語彙(選択式フォームの選択肢。UI はこれを描画するだけ) --------------------

// profileOptions は `GET /api/profile-options`。
type profileOptions struct {
	Adapters        []string            `json:"adapters"`
	Models          map[string][]string `json:"models"`
	Efforts         []string            `json:"efforts"`
	PermissionModes []string            `json:"permission_modes"`
	Sandboxes       []string            `json:"sandboxes"`
	AllowedTools    []string            `json:"allowed_tools"`
	MCPTemplates    []mcpTemplate       `json:"mcp_templates"`
	// AllowOther は「その他(自由入力)」を許す項目(未知値を受けられることの明示)。
	AllowOther []string `json:"allow_other"`
	// Projects / Profiles は他の選択式フォームが参照する実在の名前(config.repos / profiles/*.json)。
	Projects []string `json:"projects"`
	Profiles []string `json:"profiles"`
}

// mcpTemplate は mcp_servers エディタの「テンプレート挿入」。
type mcpTemplate struct {
	Name    string   `json:"name"`
	Command string   `json:"command"`
	Args    []string `json:"args"`
}

// profileVocabulary は選択肢の正本。
func profileVocabulary() profileOptions {
	return profileOptions{
		Adapters: runner.Adapters(),
		Models: map[string][]string{
			"claude":  {"haiku", "sonnet", "opus"},
			"codex":   {"gpt-5.6-luna", "gpt-5.6-terra", "gpt-5.6-sol"},
			"command": {},
		},
		Efforts:         []string{"low", "medium", "high", "xhigh", "max"},
		PermissionModes: []string{"acceptEdits", "bypassPermissions", "default"},
		Sandboxes:       []string{"read-only", "workspace-write", "danger-full-access"},
		AllowedTools:    []string{"Bash", "Write", "Edit", "WebSearch"},
		MCPTemplates: []mcpTemplate{
			{Name: "know", Command: "know", Args: []string{"mcp"}},
			{Name: "cst", Command: "cst", Args: []string{"mcp"}},
		},
		AllowOther: []string{"model", "permission_mode", "sandbox", "allowed_tools"},
	}
}

func (s *server) handleProfileOptions(w http.ResponseWriter, r *http.Request) {
	cfg := s.config()
	options := profileVocabulary()
	options.Projects = cfg.RepoLabels()
	names, err := runner.ListProfileNames(cfg.RunnerHome)
	if err != nil {
		respondValue(w, nil, domainError(err))
		return
	}
	options.Profiles = names
	respondValue(w, options, nil)
}

// --- runner プロファイル -----------------------------------------------------

// profileSummary は `GET /api/profiles` の 1 行。壊れているものも一覧には出す(理由付き)。
type profileSummary struct {
	Name    string `json:"name"`
	Adapter string `json:"adapter,omitempty"`
	Model   string `json:"model,omitempty"`
	Effort  string `json:"effort,omitempty"`
	Valid   bool   `json:"valid"`
	Error   string `json:"error,omitempty"`
}

// profilesResult は `GET /api/profiles`。
type profilesResult struct {
	Shared   []profileSummary            `json:"shared"`
	Projects map[string][]profileSummary `json:"projects"`
	Dir      string                      `json:"dir"`
}

// profileResult は `GET/PUT /api/profile`。Raw は編集対象の生 JSON(未知キーも往復させる)。
type profileResult struct {
	Name string         `json:"name"`
	Path string         `json:"path"`
	Raw  map[string]any `json:"raw"`
	// Resolved は runner が解決した後の姿(既定値の補完後。表示専用)。
	Resolved runner.Profile `json:"resolved"`
}

func (s *server) handleProfiles(w http.ResponseWriter, r *http.Request) {
	cfg := s.config()
	names, err := runner.ListProfileNames(cfg.RunnerHome)
	if err != nil {
		respondValue(w, nil, domainError(err))
		return
	}
	result := profilesResult{
		Shared:   []profileSummary{},
		Projects: map[string][]profileSummary{},
		Dir:      filepath.Join(cfg.RunnerHome, "profiles"),
	}
	for _, name := range names {
		summary := profileSummary{Name: name}
		profile, err := runner.LoadProfile(cfg.RunnerHome, name)
		if err != nil {
			summary.Error = err.Error()
		} else {
			summary.Valid = true
			summary.Adapter = profile.Adapter
			if profile.Model != nil {
				summary.Model = *profile.Model
			}
			if profile.Effort != nil {
				summary.Effort = *profile.Effort
			}
		}
		project, _, err := runner.ProfileNameParts(name)
		if err != nil {
			summary.Error = err.Error()
			result.Shared = append(result.Shared, summary)
			continue
		}
		if project == "" {
			result.Shared = append(result.Shared, summary)
		} else {
			result.Projects[project] = append(result.Projects[project], summary)
		}
	}
	respondValue(w, result, nil)
}

// readProfileRaw は profiles/<name>.json を生のまま読む(編集フォームの初期値)。
func readProfileRaw(path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, newError("profile", "プロファイルがありません: %s", path)
		}
		return nil, newError("profile", "プロファイルを読めません: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, newError("profile", "プロファイルの JSON を読めません: %s", path)
	}
	return raw, nil
}

func (s *server) handleProfileGet(w http.ResponseWriter, r *http.Request) {
	cfg := s.config()
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		badRequest(w, newError("profile", "name が必要です"))
		return
	}
	path, err := runner.ProfilePath(cfg.RunnerHome, name)
	if err != nil {
		unprocessable(w, domainError(err))
		return
	}
	raw, err := readProfileRaw(path)
	if err != nil {
		respondValue(w, nil, err)
		return
	}
	resolved, err := runner.ValidateProfile(raw, path)
	if err != nil {
		respondValue(w, nil, domainError(err))
		return
	}
	respondValue(w, profileResult{Name: name, Path: path, Raw: raw, Resolved: resolved}, nil)
}

func (s *server) handleProfilePut(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		badRequest(w, newError("profile", "name が必要です"))
		return
	}
	var raw map[string]any
	if err := decodeBody(r, &raw); err != nil {
		badRequest(w, err)
		return
	}
	s.write.Lock()
	defer s.write.Unlock()
	s.saveProfile(w, name, raw, false)
}

func (s *server) handleProfileNew(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name    string         `json:"name"`
		Profile map[string]any `json:"profile"`
	}
	if err := decodeBody(r, &body); err != nil {
		badRequest(w, err)
		return
	}
	if strings.TrimSpace(body.Name) == "" {
		badRequest(w, newError("profile", "name が必要です"))
		return
	}
	s.write.Lock()
	defer s.write.Unlock()
	s.saveProfile(w, strings.TrimSpace(body.Name), body.Profile, true)
}

// saveProfile は検証 → 書き込み → 投影キャッシュ更新。検証に落ちたらファイルには触らない。
func (s *server) saveProfile(w http.ResponseWriter, name string, raw map[string]any, mustCreate bool) {
	cfg := s.config()
	path, err := runner.ProfilePath(cfg.RunnerHome, name)
	if err != nil {
		unprocessable(w, domainError(err))
		return
	}
	if raw == nil {
		badRequest(w, newError("profile", "プロファイルの内容がありません"))
		return
	}
	_, statErr := os.Stat(path)
	if mustCreate && statErr == nil {
		conflict(w, newError("profile", "プロファイルが既に存在します: %s", name))
		return
	}
	if !mustCreate && statErr != nil {
		respondValue(w, nil, newError("profile", "プロファイルがありません: %s(新規作成は /api/profile/new)", name))
		return
	}
	// runner が start 時に通すのと同じ検証。不正は 400 + 日本語の理由。
	resolved, err := runner.ValidateProfile(raw, name)
	if err != nil {
		unprocessable(w, domainError(err))
		return
	}
	encoded, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		badRequest(w, newError("profile", "プロファイルを JSON にできません: %v", err))
		return
	}
	if err := writeFileAll(path, string(encoded)+"\n"); err != nil {
		respondValue(w, nil, newError("profile", "プロファイルを保存できません: %v", err))
		return
	}
	s.refresh() // 保存成功: 投影キャッシュを即時更新する
	respondValue(w, profileResult{Name: name, Path: path, Raw: raw, Resolved: resolved}, nil)
}

// --- cst config --------------------------------------------------------------

// configView は `GET/PUT /api/config`(編集可能な範囲 + 表示専用の解決結果)。
type configView struct {
	Path                            string                       `json:"path"`
	Home                            string                       `json:"home"`
	Repos                           map[string]string            `json:"repos"`
	Profiles                        map[string]map[string]string `json:"profiles"`
	WIP                             WIPLimits                    `json:"wip"`
	AgentReviewMaxRounds            int                          `json:"agent_review_max_rounds"`
	AutopilotMaxConsecutiveFailures int                          `json:"autopilot_max_consecutive_failures"`
	Serve                           ServeConfig                  `json:"serve"`
	Terminal                        terminalConfigView           `json:"terminal"`
	NotifyCommand                   *string                      `json:"notify_command"`
	// 以下は表示専用(このフォームでは編集しない)。
	TrackerHome      string            `json:"tracker_home"`
	RunnerHome       string            `json:"runner_home"`
	Store            string            `json:"store"`
	Bins             map[string]string `json:"bins"`
	AvailableProfile []string          `json:"available_profiles"`
	ReadOnly         []string          `json:"read_only"`
}

// terminalConfigView はトークンそのものを GET 応答へ出さない設定表示。
// PUT の token が空なら現在値を維持するので、設定 UI は token_set だけを表示できる。
type terminalConfigView struct {
	Enabled    bool                           `json:"enabled"`
	TokenSet   bool                           `json:"token_set"`
	Shells     map[string]TerminalShellConfig `json:"shells"`
	Scrollback int                            `json:"scrollback"`
}

func (s *server) configView(cfg Config) (configView, error) {
	names, err := runner.ListProfileNames(cfg.RunnerHome)
	if err != nil {
		return configView{}, domainError(err)
	}
	view := configView{
		Path: cfg.Path, Home: cfg.Home,
		Repos: cfg.Repos, Profiles: cfg.Profiles, WIP: cfg.WIP, Serve: cfg.Serve,
		Terminal: terminalConfigView{
			Enabled: cfg.Terminal.Enabled, TokenSet: strings.TrimSpace(cfg.Terminal.Token) != "",
			Shells: cfg.Terminal.Shells, Scrollback: cfg.Terminal.Scrollback,
		},
		AgentReviewMaxRounds:            cfg.AgentReviewMaxRounds,
		AutopilotMaxConsecutiveFailures: cfg.AutopilotMaxConsecutiveFailures,
		NotifyCommand:                   cfg.NotifyCommand,
		TrackerHome:                     cfg.TrackerHome, RunnerHome: cfg.RunnerHome, Store: cfg.StorePath(),
		Bins: cfg.Bins, AvailableProfile: names,
		ReadOnly: []string{"tracker_home", "runner_home", "store", "bins"},
	}
	if view.Repos == nil {
		view.Repos = map[string]string{}
	}
	if view.Profiles == nil {
		view.Profiles = map[string]map[string]string{}
	}
	if view.Bins == nil {
		view.Bins = map[string]string{}
	}
	if view.Terminal.Shells == nil {
		view.Terminal.Shells = map[string]TerminalShellConfig{}
	}
	return view, nil
}

func (s *server) handleConfigGet(w http.ResponseWriter, r *http.Request) {
	view, err := s.configView(s.config())
	respondValue(w, view, err)
}

// configPutBody は編集可能なキーだけ(未指定のキーは現行値を保つ)。
type configPutBody struct {
	Repos                           *map[string]string            `json:"repos"`
	Profiles                        *map[string]map[string]string `json:"profiles"`
	WIP                             *WIPLimits                    `json:"wip"`
	AgentReviewMaxRounds            *int                          `json:"agent_review_max_rounds"`
	AutopilotMaxConsecutiveFailures *int                          `json:"autopilot_max_consecutive_failures"`
	Serve                           *ServeConfig                  `json:"serve"`
	Terminal                        *TerminalConfig               `json:"terminal"`
	NotifyCommand                   *string                       `json:"notify_command"`
	// NotifyCommandSet は notify_command を明示的に空へ戻す指定(null との区別)。
	ClearNotifyCommand bool `json:"clear_notify_command"`
}

func (s *server) handleConfigPut(w http.ResponseWriter, r *http.Request) {
	var body configPutBody
	if err := decodeBody(r, &body); err != nil {
		badRequest(w, err)
		return
	}
	s.write.Lock()
	defer s.write.Unlock()
	cfg := s.config()

	// 既存ファイルの内容を土台にする(このフォームが扱わないキーを落とさない)。
	document := map[string]any{}
	if data, err := os.ReadFile(cfg.Path); err == nil {
		if err := json.Unmarshal(data, &document); err != nil {
			badRequest(w, newError("config", "config.json を読めません: %s", cfg.Path))
			return
		}
	}

	if body.Repos != nil {
		repos := map[string]string{}
		for label, path := range *body.Repos {
			label = strings.TrimSpace(label)
			if label == "" {
				badRequest(w, newError("config", "repos の名前が空です"))
				return
			}
			if strings.TrimSpace(path) == "" {
				unprocessable(w, newError("config", "repos.%s のパスが空です", label))
				return
			}
			repos[label] = path
		}
		document["repos"] = repos
	}
	if body.Profiles != nil {
		available, err := runner.ListProfileNames(cfg.RunnerHome)
		if err != nil {
			respondValue(w, nil, domainError(err))
			return
		}
		profiles := map[string]map[string]string{}
		for project, mapping := range *body.Profiles {
			project = strings.TrimSpace(project)
			if project == "" {
				badRequest(w, newError("config", "profiles の project が空です"))
				return
			}
			defaultName := strings.TrimSpace(mapping["default"])
			if defaultName == "" {
				badRequest(w, newError("config", "profiles.%s.default が空です", project))
				return
			}
			normalized := map[string]string{}
			for _, role := range []string{"default", "reviewer"} {
				name := strings.TrimSpace(mapping[role])
				if name == "" {
					if role == "reviewer" {
						continue
					}
					name = defaultName
				}
				profileProject, _, err := runner.ProfileNameParts(name)
				if err != nil {
					unprocessable(w, domainError(err))
					return
				}
				if profileProject != "" && profileProject != project {
					unprocessable(w, newError("config",
						"profiles.%s.%s の project 固有プロファイルが別 project です: %s",
						project, role, name))
					return
				}
				if !containsString(available, name) {
					unprocessable(w, newError("config",
						"profiles.%s.%s のプロファイルがありません: %s(実在: %s)",
						project, role, name, strings.Join(available, " / ")))
					return
				}
				normalized[role] = name
			}
			profiles[project] = normalized
		}
		document["profiles"] = profiles
	}
	if body.WIP != nil {
		if body.WIP.Global < 1 || body.WIP.PerProject < 1 {
			unprocessable(w, newError("config", "wip.global / wip.per_project は 1 以上の整数です"))
			return
		}
		document["wip"] = body.WIP
	}
	if body.AutopilotMaxConsecutiveFailures != nil {
		if *body.AutopilotMaxConsecutiveFailures < 1 {
			unprocessable(w, newError("config", "autopilot_max_consecutive_failures は 1 以上の整数です"))
			return
		}
		document["autopilot_max_consecutive_failures"] = *body.AutopilotMaxConsecutiveFailures
	}
	if body.AgentReviewMaxRounds != nil {
		if *body.AgentReviewMaxRounds < 1 {
			unprocessable(w, newError("config", "agent_review_max_rounds は 1 以上の整数です"))
			return
		}
		document["agent_review_max_rounds"] = *body.AgentReviewMaxRounds
	}
	if body.Serve != nil {
		serve := *body.Serve
		if serve.TrustedHosts == nil {
			serve.TrustedHosts = []string{}
		}
		if addr := strings.TrimSpace(serve.Addr); addr != "" {
			if err := checkAddr(addr); err != nil {
				unprocessable(w, err)
				return
			}
		}
		if serve.PollInterval < 0 {
			unprocessable(w, newError("config", "serve.poll_interval は正の数です"))
			return
		}
		document["serve"] = serve
	}
	if body.Terminal != nil {
		terminal := body.Terminal.normalized()
		if strings.TrimSpace(terminal.Token) == "" {
			terminal.Token = cfg.Terminal.Token
		}
		if terminal.Enabled && strings.TrimSpace(terminal.Token) == "" {
			unprocessable(w, newError("config",
				"terminal.enabled=true のとき terminal.token が必要です"))
			return
		}
		document["terminal"] = terminal
	}
	if body.ClearNotifyCommand {
		document["notify_command"] = nil
	} else if body.NotifyCommand != nil {
		if strings.TrimSpace(*body.NotifyCommand) == "" {
			document["notify_command"] = nil
		} else {
			document["notify_command"] = *body.NotifyCommand
		}
	}

	encoded, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		badRequest(w, newError("config", "config を JSON にできません: %v", err))
		return
	}
	encoded = append(encoded, '\n')
	diagnostics := validateConfigBytes(cfg.Home, cfg.Path, encoded)
	if hasConfigErrors(diagnostics) {
		messages := []string{}
		for _, diagnostic := range diagnostics {
			if diagnostic.Level == "error" {
				messages = append(messages, diagnostic.String())
			}
		}
		unprocessable(w, newError("config", "%s", strings.Join(messages, "\n")))
		return
	}
	if err := writeConfigAtomic(cfg.Path, encoded); err != nil {
		respondValue(w, nil, newError("config", "config を保存できません: %v", err))
		return
	}
	// 保存後は正本(ファイル)を読み直して差し替える — 正規化の結果もここで確定する。
	saved, err := LoadConfig(cfg.Home)
	if err != nil {
		respondValue(w, nil, err)
		return
	}
	s.setConfig(saved)
	s.refresh() // 保存成功: 投影キャッシュを即時更新する
	view, err := s.configView(s.config())
	respondValue(w, view, err)
}
