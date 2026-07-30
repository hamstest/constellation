package store

import (
	"errors"
	"os"
	"path/filepath"
)

func initStore(storePath string) error {
	if _, err := os.Stat(filepath.Join(storePath, ".git")); err == nil {
		return newError("init", "既に初期化されています: "+storePath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(storePath, 0o755); err != nil {
		return err
	}
	if _, err := runGit(storePath, []string{"init", "-b", "main"}); err != nil {
		return err
	}
	entriesDir := filepath.Join(storePath, "entries")
	if err := os.MkdirAll(entriesDir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(entriesDir, ".gitkeep"), []byte{}, 0o666); err != nil {
		return err
	}
	if _, err := runGit(storePath, []string{"add", "-A"}); err != nil {
		return err
	}
	args := append(append([]string{}, gitIdentity...), "commit", "-m", "know init")
	_, err := runGit(storePath, args)
	return err
}
