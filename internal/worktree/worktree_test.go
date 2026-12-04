package worktree

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@test",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestResolveBaseAndWorktree(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}

	gitRun(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-qm", "init")

	wt := filepath.Join(root, "repo-fix")
	gitRun(t, repo, "worktree", "add", "-q", "-b", "fix/login", wt)

	all, err := List(repo)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("List returned %d worktrees, want 2: %+v", len(all), all)
	}

	base, err := Resolve(repo)
	if err != nil {
		t.Fatalf("Resolve base: %v", err)
	}
	if !base.Base || base.Tag != "" {
		t.Fatalf("base = %+v, want Base=true Tag=\"\"", base)
	}

	feature, err := Resolve(wt)
	if err != nil {
		t.Fatalf("Resolve worktree: %v", err)
	}
	if feature.Base {
		t.Error("worktree marked as base")
	}
	if feature.Tag != "fix-login" {
		t.Errorf("Tag = %q, want fix-login", feature.Tag)
	}
	if feature.Branch != "fix/login" {
		t.Errorf("Branch = %q, want fix/login", feature.Branch)
	}
	if !samePath(feature.Root, repo) {
		t.Errorf("Root = %q, want %q", feature.Root, repo)
	}
}

func TestResolveNestedDirectory(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	os.MkdirAll(repo, 0o755)

	gitRun(t, repo, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a"), 0o644)
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-qm", "init")

	wt := filepath.Join(root, "repo-ventas")
	gitRun(t, repo, "worktree", "add", "-q", "-b", "feature/ventas-v2", wt)

	nested := filepath.Join(wt, "backend", "src")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}

	got, err := Resolve(nested)
	if err != nil {
		t.Fatalf("Resolve nested: %v", err)
	}
	if got.Tag != "feature-ventas-v2" {
		t.Errorf("Tag = %q, want feature-ventas-v2", got.Tag)
	}
	if !samePath(got.Path, wt) {
		t.Errorf("Path = %q, want %q", got.Path, wt)
	}
}

func TestCollidingTagsAreDisambiguated(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-qm", "init")

	wtA := filepath.Join(root, "wt-a")
	wtB := filepath.Join(root, "wt-b")
	wtC := filepath.Join(root, "wt-c")
	gitRun(t, repo, "worktree", "add", "-q", "-b", "fix/login", wtA)
	gitRun(t, repo, "worktree", "add", "-q", "-b", "fix-login", wtB)
	gitRun(t, repo, "worktree", "add", "-q", "-b", "feat/x", wtC)

	all, err := List(repo)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	info := func(path string) Info {
		for _, in := range all {
			if samePath(in.Path, path) {
				return in
			}
		}
		t.Fatalf("no worktree for %s: %+v", path, all)
		return Info{}
	}
	a, b, c := info(wtA), info(wtB), info(wtC)

	if a.Tag == b.Tag {
		t.Fatalf("colliding tags were not disambiguated: both %q", a.Tag)
	}
	for _, tag := range []string{a.Tag, b.Tag} {
		if !strings.HasPrefix(tag, "fix-login-") {
			t.Errorf("tag = %q, want a fix-login- prefix", tag)
		}
		if len(tag) > 47 {
			t.Errorf("tag = %q is longer than 47 chars", tag)
		}
	}
	if c.Tag != "feat-x" {
		t.Errorf("non-colliding tag = %q, want feat-x", c.Tag)
	}
}

func TestTwoDetachedWorktreesGetDistinctTags(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-qm", "init")

	gitRun(t, repo, "worktree", "add", "-q", "--detach", filepath.Join(root, "det-a"))
	gitRun(t, repo, "worktree", "add", "-q", "--detach", filepath.Join(root, "det-b"))

	all, err := List(repo)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	var tags []string
	for _, in := range all {
		if !in.Base {
			tags = append(tags, in.Tag)
		}
	}
	if len(tags) != 2 {
		t.Fatalf("got %d worktree tags, want 2: %v", len(tags), tags)
	}
	if tags[0] == tags[1] {
		t.Fatalf("detached tags collide: %q", tags[0])
	}
	for _, tag := range tags {
		if !strings.HasPrefix(tag, "detached-") {
			t.Errorf("tag = %q, want a detached- prefix", tag)
		}
	}
}

func TestResolveNonRepoIsErrNotRepo(t *testing.T) {
	if _, err := Resolve(t.TempDir()); err != ErrNotRepo {
		t.Fatalf("err = %v, want ErrNotRepo", err)
	}
}
