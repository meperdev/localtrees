package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeProjectConfig writes a valid project file: the migration reads ids from
// the config dir, exactly like every other command.
func writeProjectConfig(t *testing.T, dir, id string) {
	t.Helper()
	body := fmt.Sprintf(`{"name":%q,"dir":%q,"services":[{"id":"db","type":"docker","compose":"docker-compose.yml","container":"postgres-db"}]}`,
		id, t.TempDir())
	if err := os.WriteFile(filepath.Join(dir, id+".json"), []byte(body), 0o644); err != nil {
		t.Fatalf("write project %s: %v", id, err)
	}
}

// fakeDockerForMigrate installs a fake docker on PATH. It records every argv,
// maintains a stateful volume list across create/rm (so a cleanup is visible to
// a later plan), and serves `ps` from files. No test reaches real docker.
func fakeDockerForMigrate(t *testing.T, volumes, ps, failOn string) string {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls.log")
	volPath := filepath.Join(dir, "volumes.txt")
	psPath := filepath.Join(dir, "ps.txt")
	if err := os.WriteFile(volPath, []byte(volumes), 0o644); err != nil {
		t.Fatalf("write volumes: %v", err)
	}
	if err := os.WriteFile(psPath, []byte(ps), 0o644); err != nil {
		t.Fatalf("write ps: %v", err)
	}
	script := "#!/bin/sh\n" +
		"echo \"$@\" >> \"$DOCKER_LOG\"\n" +
		"case \"$1\" in\n" +
		"  info)\n" +
		"    exit 0 ;;\n" +
		"  volume)\n" +
		"    case \"$2\" in\n" +
		"      ls) cat \"$VOLUME_LS_FILE\"; exit 0 ;;\n" +
		"      create) echo \"$3\" >> \"$VOLUME_LS_FILE\"; exit 0 ;;\n" +
		"      rm)\n" +
		"        if [ -n \"$RM_FAIL\" ]; then exit 1; fi\n" +
		"        tmp=\"$(mktemp)\"\n" +
		"        grep -vxF \"$3\" \"$VOLUME_LS_FILE\" > \"$tmp\" || true\n" +
		"        mv \"$tmp\" \"$VOLUME_LS_FILE\"\n" +
		"        exit 0 ;;\n" +
		"    esac\n" +
		"    exit 0 ;;\n" +
		"  ps)\n" +
		"    if [ -n \"$PS_BUSY_NAME\" ]; then\n" +
		"      case \"$*\" in *\"$PS_BUSY_NAME\"*) cat \"$PS_FILE\" ;; esac\n" +
		"    else\n" +
		"      cat \"$PS_FILE\"\n" +
		"    fi\n" +
		"    exit 0 ;;\n" +
		"  run)\n" +
		"    if [ -n \"$FAIL_ON\" ] && echo \"$*\" | grep -q \"$FAIL_ON\"; then exit 1; fi\n" +
		"    exit 0 ;;\n" +
		"esac\n" +
		"exit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o755); err != nil {
		t.Fatalf("write fake docker: %v", err)
	}
	t.Setenv("DOCKER_LOG", logPath)
	t.Setenv("VOLUME_LS_FILE", volPath)
	t.Setenv("PS_FILE", psPath)
	t.Setenv("FAIL_ON", failOn)
	t.Setenv("PS_BUSY_NAME", "")
	t.Setenv("RM_FAIL", "")
	// Keep the standard bins reachable: the fake script itself uses cat/grep.
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	return logPath
}

func readCalls(t *testing.T, logPath string) string {
	t.Helper()
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read docker calls: %v", err)
	}
	return string(raw)
}

// The default run is a dry run: it lists the legacy → current pairs and the
// exact commands --apply would run, and never creates or copies anything.
func TestMigrateVolumesDryRunListsPairs(t *testing.T) {
	cfg := t.TempDir()
	writeProjectConfig(t, cfg, "meperpos")
	logPath := fakeDockerForMigrate(t,
		"devstack-meperpos_postgres_data\ndevstack-meperpos_cache\nother\n", "", "")

	var err error
	out := captureStdout(t, func() {
		err = cmdMigrateVolumes([]string{"--config", cfg})
	})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}

	for _, want := range []string{
		"devstack-meperpos_postgres_data → localtrees-meperpos_postgres_data",
		"devstack-meperpos_cache → localtrees-meperpos_cache",
		"docker volume create localtrees-meperpos_postgres_data",
		"docker run --rm -v devstack-meperpos_postgres_data:/from:ro -v localtrees-meperpos_postgres_data:/to alpine:3",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("dry run output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "other") {
		t.Errorf("dry run listed an unrelated volume:\n%s", out)
	}

	calls := readCalls(t, logPath)
	if strings.Contains(calls, "volume create") || strings.Contains(calls, "run --rm") {
		t.Errorf("dry run mutated docker:\n%s", calls)
	}
}

// An existing target is never overwritten: the pair is marked and no command is
// planned for it.
func TestMigrateVolumesSkipsExistingTarget(t *testing.T) {
	cfg := t.TempDir()
	writeProjectConfig(t, cfg, "meperpos")
	logPath := fakeDockerForMigrate(t,
		"devstack-meperpos_postgres_data\nlocaltrees-meperpos_postgres_data\n", "", "")

	out := captureStdout(t, func() {
		if err := cmdMigrateVolumes([]string{"--config", cfg}); err != nil {
			t.Fatalf("dry run: %v", err)
		}
	})

	if !strings.Contains(out, "(ya existe, se omite)") {
		t.Errorf("existing target was not reported:\n%s", out)
	}
	if strings.Contains(out, "docker volume create localtrees-meperpos_postgres_data") {
		t.Errorf("existing target was planned for creation:\n%s", out)
	}
	calls := readCalls(t, logPath)
	if strings.Contains(calls, "volume create") || strings.Contains(calls, "run --rm") {
		t.Errorf("existing target was mutated:\n%s", calls)
	}
}

// --apply refuses while a container mounts either side: the stacks must be
// down, and a refusal must not have touched anything.
func TestMigrateVolumesApplyRefusesWhenInUse(t *testing.T) {
	cfg := t.TempDir()
	writeProjectConfig(t, cfg, "meperpos")
	logPath := fakeDockerForMigrate(t, "devstack-meperpos_postgres_data\n", "abc123\n", "")

	err := cmdMigrateVolumes([]string{"--config", cfg, "--apply"})
	if err == nil {
		t.Fatal("apply with a container using the volume did not fail")
	}
	if !strings.Contains(err.Error(), "en uso") {
		t.Errorf("error = %q, want it to say the volume is in use", err)
	}
	calls := readCalls(t, logPath)
	if strings.Contains(calls, "volume create") || strings.Contains(calls, "run --rm") {
		t.Errorf("refused apply still mutated docker:\n%s", calls)
	}
}

// --apply creates the target and copies with the source mounted read-only,
// using the chosen image, and never deletes the source.
func TestMigrateVolumesApplyCopiesReadOnly(t *testing.T) {
	cfg := t.TempDir()
	writeProjectConfig(t, cfg, "meperpos")
	logPath := fakeDockerForMigrate(t, "devstack-meperpos_postgres_data\n", "", "")

	if err := cmdMigrateVolumes([]string{"--config", cfg, "--apply", "--image", "busybox:1"}); err != nil {
		t.Fatalf("apply: %v", err)
	}

	calls := readCalls(t, logPath)
	for _, want := range []string{
		"volume create localtrees-meperpos_postgres_data",
		"run --rm -v devstack-meperpos_postgres_data:/from:ro -v localtrees-meperpos_postgres_data:/to busybox:1 sh -c cp -a /from/. /to/",
	} {
		if !strings.Contains(calls, want) {
			t.Errorf("apply missing %q:\n%s", want, calls)
		}
	}
	if strings.Contains(calls, "volume rm") {
		t.Errorf("apply deleted a volume:\n%s", calls)
	}
}

// A failing copy stops the run: later pairs are not created. The error reports
// how far it got.
func TestMigrateVolumesApplyStopsAtFirstFailure(t *testing.T) {
	cfg := t.TempDir()
	writeProjectConfig(t, cfg, "meperpos")
	logPath := fakeDockerForMigrate(t,
		"devstack-meperpos_a\ndevstack-meperpos_b\n", "", "localtrees-meperpos_a")

	err := cmdMigrateVolumes([]string{"--config", cfg, "--apply"})
	if err == nil {
		t.Fatal("a failing copy did not fail the command")
	}

	calls := readCalls(t, logPath)
	if !strings.Contains(calls, "volume create localtrees-meperpos_a") {
		t.Errorf("first pair was not created:\n%s", calls)
	}
	if strings.Contains(calls, "volume create localtrees-meperpos_b") {
		t.Errorf("later pair was created after a failure:\n%s", calls)
	}
	if !strings.Contains(err.Error(), "copiados antes: 0") {
		t.Errorf("error = %q, want it to report progress", err)
	}
}

// A failed copy must remove the target created in this run, only that target,
// so a retry is not fooled into treating a half-filled volume as done.
func TestMigrateVolumesRemovesPartialTargetOnCopyFailure(t *testing.T) {
	cfg := t.TempDir()
	writeProjectConfig(t, cfg, "meperpos")
	logPath := fakeDockerForMigrate(t,
		"devstack-meperpos_postgres_data\n", "", "localtrees-meperpos_postgres_data")

	if err := cmdMigrateVolumes([]string{"--config", cfg, "--apply"}); err == nil {
		t.Fatal("a failing copy did not fail the command")
	}

	calls := readCalls(t, logPath)
	if !strings.Contains(calls, "volume rm localtrees-meperpos_postgres_data") {
		t.Errorf("partial target was not removed:\n%s", calls)
	}
	if strings.Contains(calls, "volume rm devstack-meperpos_postgres_data") {
		t.Errorf("cleanup removed the source:\n%s", calls)
	}

	// The cleanup is visible to the next plan: the pair must be planned again.
	out := captureStdout(t, func() {
		if err := cmdMigrateVolumes([]string{"--config", cfg}); err != nil {
			t.Fatalf("rerun dry run: %v", err)
		}
	})
	if strings.Contains(out, "(ya existe, se omite)") {
		t.Errorf("a partial target survived cleanup:\n%s", out)
	}
	if !strings.Contains(out, "docker volume create localtrees-meperpos_postgres_data") {
		t.Errorf("the pair is not planned again:\n%s", out)
	}
}

// If the cleanup itself fails, the error must tell the operator exactly how to
// remove the partial target before retrying.
func TestMigrateVolumesReportsPartialTargetWhenCleanupFails(t *testing.T) {
	cfg := t.TempDir()
	writeProjectConfig(t, cfg, "meperpos")
	fakeDockerForMigrate(t,
		"devstack-meperpos_postgres_data\n", "", "localtrees-meperpos_postgres_data")
	t.Setenv("RM_FAIL", "1")

	err := cmdMigrateVolumes([]string{"--config", cfg, "--apply"})
	if err == nil {
		t.Fatal("a failing copy did not fail the command")
	}
	want := "destino parcial localtrees-meperpos_postgres_data: borralo con 'docker volume rm localtrees-meperpos_postgres_data' antes de reintentar"
	if !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q, want it to say %q", err, want)
	}
}

// Preflight only guards pairs that will be copied. An existing target that a
// new stack mounts must not block migrating the remaining projects.
func TestMigrateVolumesPreflightSkipsExistingPairs(t *testing.T) {
	cfg := t.TempDir()
	writeProjectConfig(t, cfg, "meperpos")
	fakeDockerForMigrate(t,
		"devstack-meperpos_old\nlocaltrees-meperpos_old\ndevstack-meperpos_new\n",
		"abc123\n", "")
	t.Setenv("PS_BUSY_NAME", "localtrees-meperpos_old")

	if err := cmdMigrateVolumes([]string{"--config", cfg, "--apply"}); err != nil {
		t.Fatalf("an existing, busy target blocked a new pair: %v", err)
	}
}

// --project bounds the migration to one project.
func TestMigrateVolumesProjectFilter(t *testing.T) {
	cfg := t.TempDir()
	writeProjectConfig(t, cfg, "meperpos")
	writeProjectConfig(t, cfg, "other")
	fakeDockerForMigrate(t, "devstack-meperpos_a\ndevstack-other_b\n", "", "")

	out := captureStdout(t, func() {
		if err := cmdMigrateVolumes([]string{"--config", cfg, "--project", "meperpos"}); err != nil {
			t.Fatalf("dry run: %v", err)
		}
	})

	if !strings.Contains(out, "devstack-meperpos_a → localtrees-meperpos_a") {
		t.Errorf("filtered project missing:\n%s", out)
	}
	if strings.Contains(out, "devstack-other_b") {
		t.Errorf("--project did not filter:\n%s", out)
	}
}
