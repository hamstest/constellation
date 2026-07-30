package runner

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// resolveHome は home を `--home` > 環境変数 CONSTELLATION_HOME > `~/.constellation` の順で決める。
func resolveHome(explicit string) (string, error) {
	if explicit != "" {
		return filepath.Abs(explicit)
	}
	if fromEnv := os.Getenv("CONSTELLATION_HOME"); fromEnv != "" {
		return filepath.Abs(fromEnv)
	}
	dir, err := os.UserHomeDir()
	if err != nil {
		return "", newError("cli", "ホームディレクトリを解決できません: %v", err)
	}
	return filepath.Join(dir, ".constellation"), nil
}

func runsRoot(home string) string {
	return filepath.Join(home, "runs")
}

func profilesRoot(home string) string {
	return filepath.Join(home, "profiles")
}

var runIDPattern = regexp.MustCompile(`^run-\d{14}-\d{4}$`)

func assertRunID(runID string) (string, error) {
	if !runIDPattern.MatchString(runID) {
		return "", newError("cli", "run-id の形式が不正です: %s", runID)
	}
	return runID, nil
}

// runRoot は run ディレクトリを返す。run-id は呼び出し前に検証済みであること。
func runRoot(home, runID string) string {
	return filepath.Join(runsRoot(home), runID)
}

func stamp(now time.Time) string {
	return fmt.Sprintf("%04d%02d%02d%02d%02d%02d",
		now.Year(), int(now.Month()), now.Day(), now.Hour(), now.Minute(), now.Second())
}

func newRunID(now time.Time) string {
	n, err := rand.Int(rand.Reader, big.NewInt(10000))
	suffix := int64(0)
	if err == nil {
		suffix = n.Int64()
	}
	return fmt.Sprintf("run-%s-%04d", stamp(now), suffix)
}

// Config は `<home>/config.json`。
type Config struct {
	// MaxConcurrent は同時に running でいられる run の数。超過分の start は exit 2 で拒否する(キューは持たない)。
	MaxConcurrent int `json:"max_concurrent"`
}

var defaultConfig = Config{MaxConcurrent: 4}

// loadRunnerConfig は `<home>/config.json` を読む。存在しなければ既定値。
func loadRunnerConfig(home string) (Config, error) {
	var raw struct {
		MaxConcurrent *float64 `json:"max_concurrent"`
	}
	found, err := readJSON(filepath.Join(home, "config.json"), &raw)
	if err != nil {
		return Config{}, err
	}
	if !found {
		return defaultConfig, nil
	}
	if raw.MaxConcurrent == nil {
		return defaultConfig, nil
	}
	max := *raw.MaxConcurrent
	if max != float64(int(max)) || int(max) < 1 {
		return Config{}, newError("config", "max_concurrent は 1 以上の整数です")
	}
	return Config{MaxConcurrent: int(max)}, nil
}

// readJSON はファイルを読んで value へ復元する。存在しなければ found=false。
func readJSON(path string, value any) (bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if err := json.Unmarshal(raw, value); err != nil {
		return false, &Error{Kind: "record", Msg: fmt.Sprintf("JSON を読めません: %s", path), Exit: 1, Err: err}
	}
	return true, nil
}

// marshalJSON は TS の JSON.stringify と同じく HTML エスケープなしで直列化する。
func marshalJSON(value any, indent string) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if indent != "" {
		encoder.SetIndent("", indent)
	}
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	// Encode は末尾に改行を足す。
	return bytes.TrimRight(buffer.Bytes(), "\n"), nil
}

// marshalCompact は JSON.stringify(value) 相当(1 行・HTML エスケープなし)。
func marshalCompact(value any) string {
	raw, err := marshalJSON(value, "")
	if err != nil {
		return ""
	}
	return string(raw)
}

// writeJSON は実行中の run を読む側が壊れた JSON を掴まないよう、一時ファイル経由で置き換える。
func writeJSON(path string, value any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := marshalJSON(value, "  ")
	if err != nil {
		return err
	}
	temporary := path + ".tmp"
	if err := os.WriteFile(temporary, append(raw, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

func sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func trimRightSpace(text string) string {
	return strings.TrimRight(text, " \t\r\n\v\f")
}

// runnerEntry は detach 起動する自分自身の実行ファイル。
func runnerEntry() (string, error) {
	if override := os.Getenv("CONSTELLATION_RUNNER_ENTRY"); override != "" {
		return filepath.Abs(override)
	}
	entry, err := os.Executable()
	if err != nil {
		return "", newError("exec", "runner の実行ファイルを解決できません: %v", err)
	}
	return entry, nil
}

// nowStamp は TS の Date#toISOString と同じ形式(ミリ秒 3 桁 + Z)。
func nowStamp() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
}
