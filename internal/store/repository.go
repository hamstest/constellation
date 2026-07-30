package store

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ResolveStore は store の場所を `--store` > KNOW_STORE > `~/.constellation/store` の順で決める
// (know CLI と同じ規則。in-process の呼び出し側が写しを持たないための公開)。
func ResolveStore(cliValue string) (string, error) { return resolveStore(cliValue) }

// ListEntries は store の全エントリを名前順で返す(読み取りのみ)。
func ListEntries(storePath string) ([]Entry, error) { return listEntries(storePath) }

// ReadEntry は 1 エントリを読む(読み取りのみ)。
func ReadEntry(storePath, name string) (Entry, error) { return readEntry(storePath, name) }

func resolveStore(cliValue string) (string, error) {
	raw := cliValue
	if raw == "" {
		raw = os.Getenv("KNOW_STORE")
	}
	if raw == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", wrapError("store", "ホームディレクトリを解決できません", err)
		}
		raw = filepath.Join(home, ".constellation", "store")
	}
	absolute, err := filepath.Abs(raw)
	if err != nil {
		return "", wrapError("store", "store のパスを解決できません", err)
	}
	return filepath.Clean(absolute), nil
}

func entryDirNames(storePath string) ([]string, error) {
	dirents, err := os.ReadDir(filepath.Join(storePath, "entries"))
	if errors.Is(err, os.ErrNotExist) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(dirents))
	for _, dirent := range dirents {
		if dirent.IsDir() {
			names = append(names, dirent.Name())
		}
	}
	sort.Slice(names, func(i, j int) bool { return compareNames(names[i], names[j]) < 0 })
	return names, nil
}

func listEntries(storePath string) ([]Entry, error) {
	names, err := entryDirNames(storePath)
	if err != nil {
		return nil, err
	}
	entries := make([]Entry, 0, len(names))
	for _, name := range names {
		dir := filepath.Join(storePath, "entries", name)
		raw, readErr := os.ReadFile(filepath.Join(dir, EntryFileName))
		if errors.Is(readErr, os.ErrNotExist) {
			continue
		}
		if readErr != nil {
			return nil, readErr
		}
		entry, parseErr := parseEntry(string(raw), dir, entryRelativePath(name))
		if parseErr != nil {
			return nil, parseErr
		}
		if entry.Inject == "hint" || entry.Inject == "on-demand" {
			return nil, newError("entry", retiredInjectMessage(name, entry.Inject))
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func readEntry(storePath, name string) (Entry, error) {
	dir := filepath.Join(storePath, "entries", name)
	raw, err := os.ReadFile(filepath.Join(dir, EntryFileName))
	if errors.Is(err, os.ErrNotExist) {
		return Entry{}, newError("get", "エントリが見つかりません: "+name)
	}
	if err != nil {
		return Entry{}, err
	}
	entry, err := parseEntry(string(raw), dir, entryRelativePath(name))
	if err != nil {
		return Entry{}, err
	}
	if entry.Inject == "hint" || entry.Inject == "on-demand" {
		return Entry{}, newError("entry", retiredInjectMessage(name, entry.Inject))
	}
	return entry, nil
}

func headCommit(storePath string) (string, error) {
	result, err := runGit(storePath, []string{"rev-parse", "HEAD"})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(result.Stdout), nil
}

func isDirty(storePath string) (bool, error) {
	result, err := runGit(storePath, []string{"status", "--porcelain"})
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(result.Stdout) != "", nil
}
