// Package worktree resolves which git worktree a directory belongs to and
// turns its branch into a hostname label.
//
// This is the piece that makes parallel agent sessions possible: two checkouts
// of the same repo resolve to the same project and different tags.
package worktree

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"localtrees/internal/router"
)

// ErrNotRepo is returned when path is not inside a git work tree.
var ErrNotRepo = errors.New("no es un repositorio git")

// Info describes one worktree.
type Info struct {
	Root   string `json:"root"`   // first worktree: the repository root
	Path   string `json:"path"`   // this worktree's root
	Branch string `json:"branch"` // branch name, empty when detached
	Tag    string `json:"tag"`    // hostname label, empty for the base worktree
	Base   bool   `json:"base"`
}

// List returns every worktree of the repository containing root, base first.
func List(root string) ([]Info, error) {
	top, err := git(root, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, ErrNotRepo
	}
	top = strings.TrimSpace(top)
	if top == "" {
		return nil, ErrNotRepo
	}

	out, err := git(top, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	entries := parsePorcelain(out)
	if len(entries) == 0 {
		return nil, ErrNotRepo
	}

	infos := make([]Info, 0, len(entries))
	for i, e := range entries {
		info := Info{Root: entries[0].Path, Path: e.Path, Branch: e.Branch, Base: i == 0}
		if !info.Base {
			if info.Branch == "" {
				info.Tag = "detached"
			} else {
				info.Tag = router.Slug(info.Branch)
			}
		}
		infos = append(infos, info)
	}
	disambiguateTags(infos)
	return infos, nil
}

// disambiguateTags appends a short hash of the worktree path to every tag used
// by more than one non-base worktree. Colliding slugs (fix/login vs fix-login,
// two detached worktrees, or a 40-char cut) would otherwise claim the same
// host. Non-colliding tags keep their stable URL.
func disambiguateTags(infos []Info) {
	counts := make(map[string]int, len(infos))
	for _, info := range infos {
		if !info.Base && info.Tag != "" {
			counts[info.Tag]++
		}
	}
	for i := range infos {
		info := &infos[i]
		if info.Base || info.Tag == "" || counts[info.Tag] < 2 {
			continue
		}
		h := sha256.Sum256([]byte(info.Path))
		tag := info.Tag + "-" + hex.EncodeToString(h[:])[:6]
		if len(tag) > 47 {
			tag = tag[:47]
		}
		info.Tag = tag
	}
}

// Resolve finds the worktree containing path.
func Resolve(path string) (Info, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return Info{}, err
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}

	all, err := List(abs)
	if err != nil {
		return Info{}, err
	}
	for _, info := range all {
		if samePath(info.Path, abs) || isUnder(abs, info.Path) {
			return info, nil
		}
	}
	return all[0], nil
}

type entry struct {
	Path   string
	Branch string
}

func parsePorcelain(out string) []entry {
	var entries []entry
	var cur entry
	flush := func() {
		if cur.Path != "" {
			entries = append(entries, cur)
		}
		cur = entry{}
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case strings.HasPrefix(line, "worktree "):
			flush()
			cur.Path = strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
		case strings.HasPrefix(line, "branch "):
			ref := strings.TrimSpace(strings.TrimPrefix(line, "branch "))
			cur.Branch = strings.TrimPrefix(ref, "refs/heads/")
		}
	}
	flush()
	return entries
}

func git(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func samePath(a, b string) bool {
	return cleanReal(a) == cleanReal(b)
}

func cleanReal(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	return filepath.Clean(p)
}

func isUnder(path, dir string) bool {
	rel, err := filepath.Rel(cleanReal(dir), cleanReal(path))
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// DirExists is a small helper the daemon uses before spawning a service.
func DirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}
