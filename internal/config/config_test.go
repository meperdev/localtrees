package config

import (
	"os"
	"path/filepath"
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
