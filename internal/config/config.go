// Package config reads the on-disk localtrees project schema
// (~/.config/localtrees/<id>.json) so the daemon can consume the configs the
// legacy bash devstack CLI already wrote. Nothing is migrated or rewritten;
// the caller resolves the directory (including the legacy fallback).
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// idPattern is the DNS-safe id a project, service or task may use. Anything
// else is a config problem, never a silent skip: an id ends up in a hostname
// and a docker compose project name.
var idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)

// Service is one process or docker service declared for a project.
type Service struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Type      string `json:"type"`
	Dir       string `json:"dir"`
	Cmd       string `json:"cmd"`
	Port      int    `json:"port"`
	URL       string `json:"url"`
	Health    string `json:"health"`
	Wait      int    `json:"wait"`
	Open      bool   `json:"open"`
	Compose   string `json:"compose"`
	Container string `json:"container"`
}

// Project mirrors one project JSON file. Tasks are kept raw: the router does
// not run them, and dropping unknown fields would corrupt a config the bash
// CLI still owns.
type Project struct {
	ID       string          `json:"-"` // file name without .json
	Name     string          `json:"name"`
	Dir      string          `json:"dir"`
	Services []Service       `json:"services"`
	Tasks    json.RawMessage `json:"tasks,omitempty"`
}

// Task is one declared task (seed, migrate, studio...).
type Task struct {
	ID    string   `json:"id"`
	Label string   `json:"label"`
	Dir   string   `json:"dir"`
	Cmd   string   `json:"cmd"`
	Needs []string `json:"needs"`
}

// TaskList decodes the raw tasks block. A malformed block is reported, never
// silently ignored: a task that silently disappears is worse than an error.
func (p Project) TaskList() ([]Task, error) {
	if len(p.Tasks) == 0 {
		return nil, nil
	}
	var out []Task
	if err := json.Unmarshal(p.Tasks, &out); err != nil {
		return nil, fmt.Errorf("%s: tasks inválidas: %w", p.ID, err)
	}
	return out, nil
}

// Store is every project declared in a config directory, keyed by id.
type Store struct {
	Dir      string
	Projects map[string]Project
	Default  string
	Lang     string
}

// LoadDir reads every project file in dir. Meta files (default, lang) are
// returned as well; unreadable or malformed project files are reported and
// skipped instead of aborting the whole daemon.
func LoadDir(dir string) (*Store, []error, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("read config dir %s: %w", dir, err)
	}

	store := &Store{Dir: dir, Projects: map[string]Project{}}
	var problems []error

	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		path := filepath.Join(dir, e.Name())
		raw, err := os.ReadFile(path)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", path, err))
			continue
		}
		var p Project
		if err := json.Unmarshal(raw, &p); err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", path, err))
			continue
		}
		p.ID = id
		if !idPattern.MatchString(id) {
			problems = append(problems, fmt.Errorf("%s: project id %q must match %s", path, id, idPattern))
			continue
		}
		if p.Dir == "" {
			problems = append(problems, fmt.Errorf("%s: no \"dir\"", path))
			continue
		}
		if !filepath.IsAbs(p.Dir) {
			problems = append(problems, fmt.Errorf("%s: dir %q must be absolute", path, p.Dir))
			continue
		}
		if reason := validateServices(p.Services); reason != "" {
			problems = append(problems, fmt.Errorf("%s: %s", path, reason))
			continue
		}
		tasks, err := p.TaskList()
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %v", path, err))
			continue
		}
		if reason := validateTasks(tasks); reason != "" {
			problems = append(problems, fmt.Errorf("%s: %s", path, reason))
			continue
		}
		store.Projects[id] = p
	}

	if b, err := os.ReadFile(filepath.Join(dir, "default")); err == nil {
		store.Default = strings.TrimSpace(string(b))
	}
	if b, err := os.ReadFile(filepath.Join(dir, "lang")); err == nil {
		store.Lang = strings.TrimSpace(string(b))
	}

	return store, problems, nil
}

// validateServices reports the first invalid or duplicated service id, or "".
func validateServices(services []Service) string {
	seen := make(map[string]bool, len(services))
	for _, s := range services {
		if !idPattern.MatchString(s.ID) {
			return fmt.Sprintf("service id %q must match %s", s.ID, idPattern)
		}
		if seen[s.ID] {
			return fmt.Sprintf("duplicate service id %q", s.ID)
		}
		seen[s.ID] = true
	}
	return ""
}

// validateTasks reports the first invalid or duplicated task id, or "".
func validateTasks(tasks []Task) string {
	seen := make(map[string]bool, len(tasks))
	for _, t := range tasks {
		if !idPattern.MatchString(t.ID) {
			return fmt.Sprintf("task id %q must match %s", t.ID, idPattern)
		}
		if seen[t.ID] {
			return fmt.Sprintf("duplicate task id %q", t.ID)
		}
		seen[t.ID] = true
	}
	return ""
}

// IDs returns the project ids in stable order.
func (s *Store) IDs() []string {
	ids := make([]string, 0, len(s.Projects))
	for id := range s.Projects {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// Selected returns the projects to route: the named id when set, every project
// otherwise. An unknown id is an error, never a silent empty table.
func (s *Store) Selected(id string) ([]Project, error) {
	if id != "" {
		p, ok := s.Projects[id]
		if !ok {
			return nil, fmt.Errorf("no existe el proyecto %q en %s", id, s.Dir)
		}
		return []Project{p}, nil
	}
	out := make([]Project, 0, len(s.Projects))
	for _, id := range s.IDs() {
		out = append(out, s.Projects[id])
	}
	return out, nil
}
