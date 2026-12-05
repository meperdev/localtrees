package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	return dir
}

func TestLoadDirReadsProjectsAndMeta(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"meperpos.json":  `{"name":"MeperPOS","dir":"/tmp/MeperPOS","services":[{"id":"web","port":3003,"url":"http://localhost:3003","open":true}],"tasks":[{"id":"seed"}]}`,
		"wcmanager.json": `{"name":"WCManager","dir":"/tmp/WCManager","services":[{"id":"api","port":4000}]}`,
		"default":        "meperpos\n",
		"lang":           "es\n",
		"notes.txt":      "ignored",
	})

	store, problems, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}

	if got := store.IDs(); len(got) != 2 || got[0] != "meperpos" || got[1] != "wcmanager" {
		t.Fatalf("IDs = %v, want [meperpos wcmanager]", got)
	}
	if store.Default != "meperpos" {
		t.Errorf("Default = %q, want meperpos", store.Default)
	}
	if store.Lang != "es" {
		t.Errorf("Lang = %q, want es", store.Lang)
	}
	if got := store.Projects["meperpos"].ID; got != "meperpos" {
		t.Errorf("project ID = %q, want meperpos", got)
	}
	if got := store.Projects["meperpos"].Services[0].Port; got != 3003 {
		t.Errorf("port = %d, want 3003", got)
	}
	if len(store.Projects["meperpos"].Tasks) == 0 {
		t.Error("tasks were dropped")
	}
}

func TestLoadDirSkipsBrokenProjectsInsteadOfFailing(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"good.json":   `{"name":"Good","dir":"/tmp/good","services":[{"id":"web","port":3000}]}`,
		"broken.json": `{"name":`,
		"nodir.json":  `{"name":"NoDir","services":[]}`,
	})

	store, problems, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if len(problems) != 2 {
		t.Fatalf("problems = %d, want 2: %v", len(problems), problems)
	}
	if _, ok := store.Projects["good"]; !ok {
		t.Fatal("the valid project was not loaded")
	}
	if _, ok := store.Projects["broken"]; ok {
		t.Fatal("a malformed project was loaded")
	}
	if _, ok := store.Projects["nodir"]; ok {
		t.Fatal("a project without dir was loaded")
	}
}

func TestSelectedUnknownProjectIsAnError(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"good.json": `{"name":"Good","dir":"/tmp/good","services":[{"id":"web","port":3000}]}`,
	})
	store, _, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if _, err := store.Selected("nope"); err == nil {
		t.Fatal("expected an error for an unknown project")
	}
	if got, err := store.Selected(""); err != nil || len(got) != 1 {
		t.Fatalf("Selected(\"\") = %d projects, err=%v", len(got), err)
	}
}

func TestLoadDirMissingDirectoryIsAnError(t *testing.T) {
	if _, _, err := LoadDir(filepath.Join(t.TempDir(), "does-not-exist")); err == nil {
		t.Fatal("expected an error for a missing config dir")
	}
}

// problemFor returns the single problem mentioning file, or fails.
func problemFor(t *testing.T, problems []error, file string) {
	t.Helper()
	for _, p := range problems {
		if strings.Contains(p.Error(), file) {
			return
		}
	}
	t.Fatalf("no problem mentions %q: %v", file, problems)
}

func TestInvalidProjectIDIsAProblem(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"Bad Project.json": `{"name":"P","dir":"` + t.TempDir() + `"}`,
	})
	store, problems, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if len(store.Projects) != 0 {
		t.Fatalf("invalid project was loaded: %v", store.Projects)
	}
	problemFor(t, problems, "Bad Project.json")
}

func TestRelativeDirIsAProblem(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"p.json": `{"name":"P","dir":"relative/path"}`,
	})
	store, problems, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if _, ok := store.Projects["p"]; ok {
		t.Fatal("project with a relative dir was loaded")
	}
	problemFor(t, problems, "p.json")
}

func TestInvalidOrDuplicateServiceIDIsAProblem(t *testing.T) {
	cases := map[string]string{
		"invalid":   `{"name":"P","dir":"` + t.TempDir() + `","services":[{"id":"Web App"}]}`,
		"duplicate": `{"name":"P","dir":"` + t.TempDir() + `","services":[{"id":"web"},{"id":"web"}]}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{"p.json": body})
			store, problems, err := LoadDir(dir)
			if err != nil {
				t.Fatalf("LoadDir: %v", err)
			}
			if _, ok := store.Projects["p"]; ok {
				t.Fatal("project with a bad service id was loaded")
			}
			problemFor(t, problems, "p.json")
		})
	}
}

func TestInvalidOrDuplicateTaskIDIsAProblem(t *testing.T) {
	cases := map[string]string{
		"invalid":   `{"name":"P","dir":"` + t.TempDir() + `","tasks":[{"id":"Seed Task"}]}`,
		"duplicate": `{"name":"P","dir":"` + t.TempDir() + `","tasks":[{"id":"seed"},{"id":"seed"}]}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{"p.json": body})
			store, problems, err := LoadDir(dir)
			if err != nil {
				t.Fatalf("LoadDir: %v", err)
			}
			if _, ok := store.Projects["p"]; ok {
				t.Fatal("project with a bad task id was loaded")
			}
			problemFor(t, problems, "p.json")
		})
	}
}

func TestMalformedTasksIsAProblem(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"p.json": `{"name":"P","dir":"` + t.TempDir() + `","tasks":{"not":"a list"}}`,
	})
	store, problems, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if _, ok := store.Projects["p"]; ok {
		t.Fatal("project with malformed tasks was loaded")
	}
	problemFor(t, problems, "p.json")
}

func TestValidConfigStillLoads(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"p.json": `{"name":"P","dir":"` + t.TempDir() + `","services":[{"id":"web-1"},{"id":"api_2"}],"tasks":[{"id":"seed"},{"id":"migrate-2"}]}`,
	})
	store, problems, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	if _, ok := store.Projects["p"]; !ok {
		t.Fatal("valid project was not loaded")
	}
}

func TestTaskListDecodesAndRejectsGarbage(t *testing.T) {
	ok := Project{Tasks: []byte(`[{"id":"seed","cmd":"npm run seed","needs":["db"]},{"id":"migrate","label":"Migrar","dir":"backend","cmd":"npx prisma migrate dev"}]`)}
	list, err := ok.TaskList()
	if err != nil {
		t.Fatalf("TaskList: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("got %d tasks, want 2", len(list))
	}
	if list[0].ID != "seed" || len(list[0].Needs) != 1 || list[0].Needs[0] != "db" {
		t.Errorf("seed decoded wrong: %+v", list[0])
	}
	if list[1].Dir != "backend" || list[1].Label != "Migrar" {
		t.Errorf("migrate decoded wrong: %+v", list[1])
	}

	bad := Project{ID: "x", Tasks: []byte(`{"not":"a list"}`)}
	if _, err := bad.TaskList(); err == nil {
		t.Fatal("expected an error for a malformed tasks block")
	}
}

func TestValidRoutesLoad(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"p.json": `{"name":"P","dir":"` + t.TempDir() + `","services":[
			{"id":"web","routes":[{"path":"/api","service":"api","strip_prefix":true}]},
			{"id":"api"}]}`,
	})
	store, problems, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	routes := store.Projects["p"].Services[0].Routes
	if len(routes) != 1 {
		t.Fatalf("routes = %d, want 1: %+v", len(routes), routes)
	}
	if routes[0].Path != "/api" || routes[0].Service != "api" || !routes[0].StripPrefix {
		t.Errorf("route decoded wrong: %+v", routes[0])
	}
}

func TestInvalidRouteIsAProblem(t *testing.T) {
	cases := map[string]string{
		"no leading slash": `[{"path":"api","service":"api"}]`,
		"dot dot":          `[{"path":"/a/../b","service":"api"}]`,
		"trailing slash":   `[{"path":"/api/","service":"api"}]`,
		"bare slash":       `[{"path":"/","service":"api"}]`,
		"query":            `[{"path":"/api?x","service":"api"}]`,
		"fragment":         `[{"path":"/api#x","service":"api"}]`,
		"too long":         `[{"path":"/` + strings.Repeat("a", 101) + `","service":"api"}]`,
		"unknown service":  `[{"path":"/api","service":"nope"}]`,
		"self route":       `[{"path":"/api","service":"web"}]`,
		"duplicate path":   `[{"path":"/api","service":"api"},{"path":"/api","service":"api"}]`,
	}
	for name, routes := range cases {
		t.Run(name, func(t *testing.T) {
			body := `{"name":"P","dir":"` + t.TempDir() + `","services":[` +
				`{"id":"web","routes":` + routes + `},{"id":"api"}]}`
			dir := writeFiles(t, map[string]string{"p.json": body})
			store, problems, err := LoadDir(dir)
			if err != nil {
				t.Fatalf("LoadDir: %v", err)
			}
			if _, ok := store.Projects["p"]; ok {
				t.Fatal("project with an invalid route was loaded")
			}
			problemFor(t, problems, "p.json")
		})
	}
}
