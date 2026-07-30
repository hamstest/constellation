package tracker

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func git(home string, args ...string) (string, error) {
	c := exec.Command("git", args...)
	c.Dir = home
	var out strings.Builder
	c.Stdout = &out
	c.Stderr = &out
	e := c.Run()
	if e != nil {
		return out.String(), errf("git", "git %s failed%s", strings.Join(args, " "), func() string {
			if out.Len() == 0 {
				return ""
			}
			return ":\n" + out.String()
		}())
	}
	return out.String(), nil
}
func ensureHome(home string) error {
	if e := os.MkdirAll(home, 0755); e != nil {
		return e
	}
	out, e := git(home, "rev-parse", "--show-toplevel")
	top := strings.TrimSpace(out)
	abs, _ := filepath.Abs(home)
	if e != nil || !samePath(top, abs) {
		_, e = git(home, "init")
		return e
	}
	return nil
}
func samePath(a, b string) bool {
	aa, _ := filepath.EvalSymlinks(a)
	if aa == "" {
		aa = a
	}
	bb, _ := filepath.EvalSymlinks(b)
	if bb == "" {
		bb = b
	}
	return strings.EqualFold(filepath.Clean(aa), filepath.Clean(bb))
}
func commitRequest(home, file, message string) error {
	if _, e := git(home, "add", "--", file); e != nil {
		return e
	}
	_, e := git(home, "-c", "user.name=tracker", "-c", "user.email=tracker@constellation.local", "-c", "commit.gpgsign=false", "commit", "--only", "-m", message, "--", file)
	return e
}
