// Package constellation は conductor(cst)を実装する。
//
// 合成は各ドメインのライブラリ関数を直接呼ぶ。CLI は同じ関数を公開する操作面であり、
// dry-run が表示する CLI 等価コマンド列はそのまま手で再現できる(design-c5)。
package constellation

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const defaultAutopilotMaxConsecutiveFailures = 3
const defaultAgentReviewMaxRounds = 2
const defaultTerminalScrollback = 10000

// TerminalShellConfig は Web ターミナルから起動できるシェルの定義。
type TerminalShellConfig struct {
	Command []string `json:"command"`
	CWD     string   `json:"cwd"`
}

// TerminalConfig は operator 用 Web ターミナルの設定。
// シェルを公開する機能なので、明示的に有効化し、別途トークンを設定した時だけ動く。
type TerminalConfig struct {
	Enabled    bool                           `json:"enabled"`
	Token      string                         `json:"token"`
	Shells     map[string]TerminalShellConfig `json:"shells"`
	Scrollback int                            `json:"scrollback"`
}

func (c TerminalConfig) normalized() TerminalConfig {
	if c.Shells == nil {
		c.Shells = map[string]TerminalShellConfig{}
	}
	if c.Scrollback <= 0 {
		c.Scrollback = defaultTerminalScrollback
	}
	return c
}

// WIPLimits は同時に進行してよい依頼数の上限。
type WIPLimits struct {
	Global     int `json:"global"`
	PerProject int `json:"per_project"`
}

// Config は `<home>/config.json`(design-c5 の config 形式)。
type Config struct {
	TrackerHome string                       `json:"tracker_home"`
	RunnerHome  string                       `json:"runner_home"`
	Repos       map[string]string            `json:"repos"`
	Profiles    map[string]map[string]string `json:"profiles"`
	WIP         WIPLimits                    `json:"wip"`
	// AgentReviewMaxRounds limits agent review attempts per Change.
	AgentReviewMaxRounds int `json:"agent_review_max_rounds"`
	// AutopilotMaxConsecutiveFailures は serve の自動運転を止める連続失敗数。
	AutopilotMaxConsecutiveFailures int               `json:"autopilot_max_consecutive_failures"`
	NotifyCommand                   *string           `json:"notify_command"`
	Bins                            map[string]string `json:"bins"`
	// Store は知識ストア(know)の場所。空なら KNOW_STORE > `<home>/store` の順で解決する
	// (know CLI の `--store > KNOW_STORE > ~/.constellation/store` を cst home に読み替えた規則)。
	Store string `json:"store"`
	// Serve は `cst serve`(C6)の設定。未設定でも既定値で動く(serve.go の normalized)。
	Serve ServeConfig `json:"serve"`
	// Terminal は operator 用 Web ターミナル。既定では無効。
	Terminal TerminalConfig `json:"terminal"`

	// Home は config の親ディレクトリ(state/ の置き場でもある)。
	Home string `json:"-"`
	// Path は読んだ config ファイル。存在しなくても既定値で動く。
	Path string `json:"-"`
}

// ResolveHome は home を `--home` > 環境変数 CONSTELLATION_HOME > `~/.constellation` の順で決める
// (tracker / runner と同じ規約)。
func ResolveHome(explicit string) string {
	if explicit != "" {
		return absolute(expandUser(explicit))
	}
	if fromEnv := os.Getenv("CONSTELLATION_HOME"); fromEnv != "" {
		return absolute(expandUser(fromEnv))
	}
	dir, err := os.UserHomeDir()
	if err != nil {
		return absolute(".constellation")
	}
	return filepath.Join(dir, ".constellation")
}

func expandUser(path string) string {
	if path != "~" && !strings.HasPrefix(path, "~/") && !strings.HasPrefix(path, `~\`) {
		return path
	}
	dir, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	if path == "~" {
		return dir
	}
	return filepath.Join(dir, path[2:])
}

func absolute(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	return abs
}

// LoadConfig は `<home>/config.json` を読む。無ければ既定値(基底の欠如に tolerant)。
func LoadConfig(home string) (Config, error) {
	config := Config{
		Home:  home,
		Path:  filepath.Join(home, "config.json"),
		Repos: map[string]string{},
	}
	raw, err := os.ReadFile(config.Path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return config, err
	}
	if err == nil {
		if err := json.Unmarshal(raw, &config); err != nil {
			return config, &Error{Kind: "config", Msg: "config.json を読めません: " + config.Path, Exit: 1}
		}
	}
	config.Home = home
	config.Path = filepath.Join(home, "config.json")
	if config.TrackerHome == "" {
		config.TrackerHome = filepath.Join(home, "tracker")
	}
	config.TrackerHome = absolute(expandUser(config.TrackerHome))
	if config.RunnerHome == "" {
		config.RunnerHome = home
	}
	config.RunnerHome = absolute(expandUser(config.RunnerHome))
	if config.Repos == nil {
		config.Repos = map[string]string{}
	}
	for label, path := range config.Repos {
		config.Repos[label] = absolute(expandUser(path))
	}
	if config.WIP.Global <= 0 {
		config.WIP.Global = 3
	}
	if config.WIP.PerProject <= 0 {
		config.WIP.PerProject = 2
	}
	if config.AutopilotMaxConsecutiveFailures <= 0 {
		config.AutopilotMaxConsecutiveFailures = defaultAutopilotMaxConsecutiveFailures
	}
	if config.AgentReviewMaxRounds <= 0 {
		config.AgentReviewMaxRounds = defaultAgentReviewMaxRounds
	}
	config.Serve = config.Serve.normalized()
	config.Terminal = config.Terminal.normalized()
	return config, nil
}

// ConfigDiagnostic は `cst config validate` と serve の保存前検証で共有する診断。
// Path は typo の位置を機械的に特定できる JSON path。
type ConfigDiagnostic struct {
	Level   string `json:"level"`
	Path    string `json:"path"`
	Message string `json:"message"`
}

func (d ConfigDiagnostic) String() string {
	return fmt.Sprintf("%s %s: %s", d.Level, d.Path, d.Message)
}

// ValidateConfig は config.json の未知キー・型・参照先を検査する。
// 未知キーは warning、それ以外は error。LoadConfig の tolerant reader は変えない。
func ValidateConfig(home string) []ConfigDiagnostic {
	path := filepath.Join(home, "config.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []ConfigDiagnostic{{Level: "error", Path: "$", Message: "config.json がありません: " + path}}
		}
		return []ConfigDiagnostic{{Level: "error", Path: "$", Message: "config.json を読めません: " + err.Error()}}
	}
	return validateConfigBytes(home, path, raw)
}

func validateConfigBytes(home, path string, raw []byte) []ConfigDiagnostic {
	var document any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&document); err != nil {
		return []ConfigDiagnostic{{Level: "error", Path: "$", Message: "JSON を読めません: " + err.Error()}}
	}
	if err := ensureJSONEOF(decoder); err != nil {
		return []ConfigDiagnostic{{Level: "error", Path: "$", Message: "JSON の末尾に余分な値があります"}}
	}
	root, ok := document.(map[string]any)
	if !ok {
		return []ConfigDiagnostic{{Level: "error", Path: "$", Message: "object である必要があります"}}
	}

	diagnostics := validateConfigShape(root)
	if hasConfigErrors(diagnostics) {
		return diagnostics
	}

	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return append(diagnostics, ConfigDiagnostic{Level: "error", Path: "$", Message: "設定を解釈できません: " + err.Error()})
	}
	cfg.Home = home
	cfg.Path = path
	if cfg.TrackerHome == "" {
		cfg.TrackerHome = filepath.Join(home, "tracker")
	}
	cfg.TrackerHome = absolute(expandUser(cfg.TrackerHome))
	if cfg.RunnerHome == "" {
		cfg.RunnerHome = home
	}
	cfg.RunnerHome = absolute(expandUser(cfg.RunnerHome))
	if cfg.Repos == nil {
		cfg.Repos = map[string]string{}
	}
	for label, repoPath := range cfg.Repos {
		cfg.Repos[label] = absolute(expandUser(repoPath))
	}

	checkPath := func(jsonPath, target string) {
		if strings.TrimSpace(target) == "" {
			diagnostics = append(diagnostics, ConfigDiagnostic{Level: "error", Path: jsonPath, Message: "パスが空です"})
			return
		}
		if _, err := os.Stat(target); err != nil {
			diagnostics = append(diagnostics, ConfigDiagnostic{
				Level: "error", Path: jsonPath, Message: "参照先がありません: " + target,
			})
		}
	}
	checkPath("$.tracker_home", cfg.TrackerHome)
	checkPath("$.runner_home", cfg.RunnerHome)
	checkPath("$.store", cfg.StorePath())
	for label, repoPath := range cfg.Repos {
		checkPath(jsonPathField("$.repos", label), repoPath)
	}
	for name, binary := range cfg.Bins {
		checkPath(jsonPathField("$.bins", name), absolute(expandUser(binary)))
	}
	sortConfigDiagnostics(diagnostics)
	return diagnostics
}

func ensureJSONEOF(decoder *json.Decoder) error {
	var extra any
	err := decoder.Decode(&extra)
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err == nil {
		return errors.New("extra JSON value")
	}
	return err
}

func validateConfigShape(root map[string]any) []ConfigDiagnostic {
	diagnostics := []ConfigDiagnostic{}
	knownRoot := map[string]bool{
		"tracker_home": true, "runner_home": true, "repos": true, "profiles": true,
		"wip": true, "autopilot_max_consecutive_failures": true, "notify_command": true,
		"agent_review_max_rounds": true, "bins": true, "store": true, "serve": true,
		"terminal": true,
	}
	for key := range root {
		if !knownRoot[key] {
			diagnostics = append(diagnostics, unknownConfigKey(jsonPathField("$", key)))
		}
	}

	checkString := func(key string, nullable bool) {
		value, exists := root[key]
		if !exists || (nullable && value == nil) {
			return
		}
		if _, ok := value.(string); !ok {
			diagnostics = append(diagnostics, configTypeError(jsonPathField("$", key), "string"))
		}
	}
	checkString("tracker_home", false)
	checkString("runner_home", false)
	checkString("store", false)
	checkString("notify_command", true)

	for _, key := range []string{"repos", "bins"} {
		value, exists := root[key]
		if !exists {
			continue
		}
		object, ok := value.(map[string]any)
		if !ok {
			diagnostics = append(diagnostics, configTypeError(jsonPathField("$", key), "object"))
			continue
		}
		for child, childValue := range object {
			if _, ok := childValue.(string); !ok {
				diagnostics = append(diagnostics, configTypeError(jsonPathField(jsonPathField("$", key), child), "string"))
			}
		}
	}

	if value, exists := root["profiles"]; exists {
		profiles, ok := value.(map[string]any)
		if !ok {
			diagnostics = append(diagnostics, configTypeError("$.profiles", "object"))
		} else {
			for project, rawMapping := range profiles {
				path := jsonPathField("$.profiles", project)
				mapping, ok := rawMapping.(map[string]any)
				if !ok {
					diagnostics = append(diagnostics, configTypeError(path, "object"))
					continue
				}
				for key, rawValue := range mapping {
					childPath := jsonPathField(path, key)
					if key != "default" && key != "reviewer" {
						diagnostics = append(diagnostics, unknownConfigKey(childPath))
						continue
					}
					if _, ok := rawValue.(string); !ok {
						diagnostics = append(diagnostics, configTypeError(childPath, "string"))
					}
				}
			}
		}
	}

	if value, exists := root["wip"]; exists {
		diagnostics = append(diagnostics, validateFixedObject("$.wip", value,
			map[string]string{"global": "integer", "per_project": "integer"})...)
		if object, ok := value.(map[string]any); ok {
			for _, key := range []string{"global", "per_project"} {
				if rawValue, exists := object[key]; exists && isJSONInteger(rawValue) && jsonInteger(rawValue) < 1 {
					diagnostics = append(diagnostics, ConfigDiagnostic{
						Level: "error", Path: jsonPathField("$.wip", key), Message: "1 以上である必要があります",
					})
				}
			}
		}
	}
	if value, exists := root["serve"]; exists {
		diagnostics = append(diagnostics, validateFixedObject("$.serve", value,
			map[string]string{"addr": "string", "poll_interval": "number", "autopilot": "boolean", "trusted_hosts": "array"})...)
		if object, ok := value.(map[string]any); ok {
			if rawAddr, exists := object["addr"]; exists {
				if addr, ok := rawAddr.(string); ok && strings.TrimSpace(addr) != "" {
					if err := checkAddr(addr); err != nil {
						diagnostics = append(diagnostics, ConfigDiagnostic{Level: "error", Path: "$.serve.addr", Message: err.Error()})
					}
				}
			}
			if rawPoll, exists := object["poll_interval"]; exists && isJSONNumber(rawPoll) && jsonFloat(rawPoll) <= 0 {
				diagnostics = append(diagnostics, ConfigDiagnostic{
					Level: "error", Path: "$.serve.poll_interval", Message: "正の数である必要があります",
				})
			}
			if rawHosts, exists := object["trusted_hosts"]; exists {
				if hosts, ok := rawHosts.([]any); ok {
					for index, rawHost := range hosts {
						host, ok := rawHost.(string)
						if !ok {
							diagnostics = append(diagnostics, configTypeError(fmt.Sprintf("$.serve.trusted_hosts[%d]", index), "string"))
						} else if strings.TrimSpace(host) == "" {
							diagnostics = append(diagnostics, ConfigDiagnostic{Level: "error", Path: fmt.Sprintf("$.serve.trusted_hosts[%d]", index), Message: "empty hostname is not allowed"})
						}
					}
				}
			}
		}
	}
	if value, exists := root["terminal"]; exists {
		diagnostics = append(diagnostics, validateTerminalConfigShape(value)...)
	}
	if value, exists := root["autopilot_max_consecutive_failures"]; exists {
		if !isJSONInteger(value) {
			diagnostics = append(diagnostics, configTypeError("$.autopilot_max_consecutive_failures", "integer"))
		} else if jsonInteger(value) < 1 {
			diagnostics = append(diagnostics, ConfigDiagnostic{
				Level: "error", Path: "$.autopilot_max_consecutive_failures", Message: "1 以上である必要があります",
			})
		}
	}
	if value, exists := root["agent_review_max_rounds"]; exists {
		if !isJSONInteger(value) {
			diagnostics = append(diagnostics, configTypeError("$.agent_review_max_rounds", "integer"))
		} else if jsonInteger(value) < 1 {
			diagnostics = append(diagnostics, ConfigDiagnostic{
				Level: "error", Path: "$.agent_review_max_rounds", Message: "1 以上である必要があります",
			})
		}
	}
	sortConfigDiagnostics(diagnostics)
	return diagnostics
}

func validateTerminalConfigShape(value any) []ConfigDiagnostic {
	const terminalPath = "$.terminal"
	diagnostics := validateFixedObject(terminalPath, value, map[string]string{
		"enabled": "boolean", "token": "string", "shells": "object", "scrollback": "integer",
	})
	object, ok := value.(map[string]any)
	if !ok {
		return diagnostics
	}
	if enabled, ok := object["enabled"].(bool); ok && enabled {
		token, _ := object["token"].(string)
		if strings.TrimSpace(token) == "" {
			diagnostics = append(diagnostics, ConfigDiagnostic{
				Level: "error", Path: terminalPath + ".token",
				Message: "terminal.enabled=true のとき空にできません",
			})
		}
	}
	if raw, exists := object["scrollback"]; exists && isJSONInteger(raw) && jsonInteger(raw) < 1 {
		diagnostics = append(diagnostics, ConfigDiagnostic{
			Level: "error", Path: terminalPath + ".scrollback", Message: "1 以上である必要があります",
		})
	}
	rawShells, exists := object["shells"]
	if !exists {
		sortConfigDiagnostics(diagnostics)
		return diagnostics
	}
	shells, ok := rawShells.(map[string]any)
	if !ok {
		sortConfigDiagnostics(diagnostics)
		return diagnostics
	}
	for name, rawShell := range shells {
		shellPath := jsonPathField(terminalPath+".shells", name)
		if strings.TrimSpace(name) == "" {
			diagnostics = append(diagnostics, ConfigDiagnostic{
				Level: "error", Path: shellPath, Message: "シェル名が空です",
			})
		}
		diagnostics = append(diagnostics, validateFixedObject(shellPath, rawShell,
			map[string]string{"command": "array", "cwd": "string"})...)
		shell, ok := rawShell.(map[string]any)
		if !ok {
			continue
		}
		rawCommand, exists := shell["command"]
		if !exists {
			diagnostics = append(diagnostics, ConfigDiagnostic{
				Level: "error", Path: shellPath + ".command", Message: "command が必要です",
			})
			continue
		}
		command, ok := rawCommand.([]any)
		if !ok {
			continue
		}
		if len(command) == 0 {
			diagnostics = append(diagnostics, ConfigDiagnostic{
				Level: "error", Path: shellPath + ".command", Message: "1 要素以上である必要があります",
			})
		}
		for index, argument := range command {
			argumentPath := fmt.Sprintf("%s.command[%d]", shellPath, index)
			text, ok := argument.(string)
			if !ok {
				diagnostics = append(diagnostics, configTypeError(argumentPath, "string"))
			} else if strings.TrimSpace(text) == "" {
				diagnostics = append(diagnostics, ConfigDiagnostic{
					Level: "error", Path: argumentPath, Message: "空にできません",
				})
			}
		}
	}
	sortConfigDiagnostics(diagnostics)
	return diagnostics
}

func validateFixedObject(path string, value any, fields map[string]string) []ConfigDiagnostic {
	object, ok := value.(map[string]any)
	if !ok {
		return []ConfigDiagnostic{configTypeError(path, "object")}
	}
	diagnostics := []ConfigDiagnostic{}
	for key, child := range object {
		childPath := jsonPathField(path, key)
		want, known := fields[key]
		if !known {
			diagnostics = append(diagnostics, unknownConfigKey(childPath))
			continue
		}
		valid := false
		switch want {
		case "string":
			_, valid = child.(string)
		case "boolean":
			_, valid = child.(bool)
		case "integer":
			valid = isJSONInteger(child)
		case "number":
			valid = isJSONNumber(child)
		case "object":
			_, valid = child.(map[string]any)
		case "array":
			_, valid = child.([]any)
		}
		if !valid {
			diagnostics = append(diagnostics, configTypeError(childPath, want))
		}
	}
	return diagnostics
}

func unknownConfigKey(path string) ConfigDiagnostic {
	return ConfigDiagnostic{Level: "warning", Path: path, Message: "未知のキーです"}
}

func configTypeError(path, want string) ConfigDiagnostic {
	return ConfigDiagnostic{Level: "error", Path: path, Message: want + " である必要があります"}
}

func isJSONInteger(value any) bool {
	number, ok := value.(json.Number)
	if !ok {
		return false
	}
	_, err := number.Int64()
	return err == nil
}

func jsonInteger(value any) int64 {
	number, _ := value.(json.Number)
	result, _ := number.Int64()
	return result
}

func isJSONNumber(value any) bool {
	number, ok := value.(json.Number)
	if !ok {
		return false
	}
	_, err := number.Float64()
	return err == nil
}

func jsonFloat(value any) float64 {
	number, _ := value.(json.Number)
	result, _ := number.Float64()
	return result
}

func jsonPathField(parent, field string) string {
	if field != "" {
		valid := true
		for index, r := range field {
			if !(r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || index > 0 && r >= '0' && r <= '9') {
				valid = false
				break
			}
		}
		if valid {
			return parent + "." + field
		}
	}
	encoded, _ := json.Marshal(field)
	return parent + "[" + string(encoded) + "]"
}

func hasConfigErrors(diagnostics []ConfigDiagnostic) bool {
	for _, diagnostic := range diagnostics {
		if diagnostic.Level == "error" {
			return true
		}
	}
	return false
}

func sortConfigDiagnostics(diagnostics []ConfigDiagnostic) {
	sort.SliceStable(diagnostics, func(i, j int) bool {
		if diagnostics[i].Path == diagnostics[j].Path {
			return diagnostics[i].Level < diagnostics[j].Level
		}
		return diagnostics[i].Path < diagnostics[j].Path
	})
}

// writeConfigAtomic は同じディレクトリの一時ファイルを rename して config を置き換える。
// 現在の内容は置換前に `<path>.bak` へコピーし、常に直前 1 世代だけを残す。
func writeConfigAtomic(path string, content []byte) (resultErr error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	temp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer func() {
		_ = temp.Close()
		_ = os.Remove(tempPath)
	}()
	if err := temp.Chmod(0o644); err != nil {
		return err
	}
	if _, err := temp.Write(content); err != nil {
		return err
	}
	if err := temp.Sync(); err != nil {
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}

	previous, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := writeBackupAtomic(path+".bak", previous); err != nil {
			return err
		}
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	if err := os.Rename(tempPath, path); err != nil {
		return err
	}
	return nil
}

func writeBackupAtomic(path string, content []byte) error {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer func() {
		_ = temp.Close()
		_ = os.Remove(tempPath)
	}()
	if err := temp.Chmod(0o644); err != nil {
		return err
	}
	if _, err := temp.Write(content); err != nil {
		return err
	}
	if err := temp.Sync(); err != nil {
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempPath, path); err != nil {
		// Windows の既存ファイル置換が使えない環境では backup だけを入れ替える。
		if removeErr := os.Remove(path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return err
		}
		return os.Rename(tempPath, path)
	}
	return nil
}

// StateDir は分流台帳などを置く `<home>/state`(他はすべて導出)。
func (c Config) StateDir() string { return filepath.Join(c.Home, "state") }

// StorePath は知識ストアの場所(config.store > 環境変数 KNOW_STORE > `<home>/store`)。
func (c Config) StorePath() string {
	if raw := strings.TrimSpace(c.Store); raw != "" {
		return absolute(expandUser(raw))
	}
	if raw := strings.TrimSpace(os.Getenv("KNOW_STORE")); raw != "" {
		return absolute(expandUser(raw))
	}
	return filepath.Join(c.Home, "store")
}

// contractsDir は run へ渡す整形済み契約の置き場。
func (c Config) contractsDir() string { return filepath.Join(c.StateDir(), "contracts") }

// RepoFor は project ラベルから対象リポジトリを解決する。
func (c Config) RepoFor(project string) (label, path string, ok bool) {
	if project == "" {
		return "", "", false
	}
	if path, ok := c.Repos[project]; ok {
		return project, path, true
	}
	return "", "", false
}

// RepoPath はリポジトリラベルからパスを引く。
func (c Config) RepoPath(label string) (string, bool) {
	path, ok := c.Repos[label]
	return path, ok
}

// RepoLabels は決定的な順序のリポジトリラベル列。
func (c Config) RepoLabels() []string {
	labels := make([]string, 0, len(c.Repos))
	for label := range c.Repos {
		labels = append(labels, label)
	}
	sortStrings(labels)
	return labels
}

// ProfileFor は project の既定実行プロファイル名。未設定なら空。
func (c Config) ProfileFor(project string) string {
	if c.Profiles == nil {
		return ""
	}
	if profiles, ok := c.Profiles[project]; ok {
		return profiles["default"]
	}
	return ""
}

// ReviewerProfileFor resolves the project-specific reviewer, falling back to
// the shared reviewer profile name.
func (c Config) ReviewerProfileFor(project string) string {
	if profiles, ok := c.Profiles[project]; ok {
		if reviewer := strings.TrimSpace(profiles["reviewer"]); reviewer != "" {
			return reviewer
		}
	}
	return "reviewer"
}
