package main

import (
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"

	"localtrees/internal/config"
	"localtrees/internal/docker"
)

// volumePair is one legacy compose volume and the name localtrees gives it
// today. Existing marks a target that is already there and must be preserved.
type volumePair struct {
	Project string
	Source  string
	Target  string
	Exists  bool
}

// cmdMigrateVolumes copies the volumes of the legacy `devstack-<id>` compose
// project onto the names localtrees isolates today. It is CLI-only: a data
// migration is a deliberate operator action, never something an agent can
// trigger through MCP. A dry run is the default; --apply copies.
func cmdMigrateVolumes(args []string) error {
	fs := flag.NewFlagSet("migrate-volumes", flag.ExitOnError)
	var c common
	addCommon(fs, &c)
	from := fs.String("from", "devstack", "prefijo del proyecto compose legado")
	project := fs.String("project", "", "migrar solo este proyecto")
	image := fs.String("image", "alpine:3", "imagen para copiar los volúmenes")
	apply := fs.Bool("apply", false, "copiar de verdad (sin esto es una simulación)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	store, problems, err := config.LoadDir(c.configDir())
	if err != nil {
		return err
	}
	for _, p := range problems {
		fmt.Fprintln(os.Stderr, "localtrees:", p)
	}
	projects, err := store.Selected(*project)
	if err != nil {
		return err
	}

	cl := docker.Detect()
	names, err := cl.Volumes()
	if err != nil {
		return err
	}
	pairs := planVolumeMigration(projects, *from, names)

	if !*apply {
		printVolumePlan(pairs, *image)
		return nil
	}
	return applyVolumePlan(cl, pairs, *image)
}

// planVolumeMigration maps every existing legacy volume to the name Isolate
// gives the same top-level volume today. It is pure, so the mapping is testable
// without docker.
func planVolumeMigration(projects []config.Project, from string, names []string) []volumePair {
	existing := make(map[string]bool, len(names))
	for _, n := range names {
		existing[n] = true
	}

	var pairs []volumePair
	for _, p := range projects {
		legacy := docker.ComposeProjectNameWithPrefix(from, p.ID)
		prefix := legacy + "_"
		target := docker.ComposeProjectName(p.ID)
		for _, src := range names {
			if !strings.HasPrefix(src, prefix) {
				continue
			}
			top := strings.TrimPrefix(src, prefix)
			if top == "" {
				continue
			}
			dst := docker.VolumeName(target, top)
			pairs = append(pairs, volumePair{
				Project: p.ID,
				Source:  src,
				Target:  dst,
				Exists:  existing[dst],
			})
		}
	}
	sort.Slice(pairs, func(i, j int) bool { return pairs[i].Source < pairs[j].Source })
	return pairs
}

// printVolumePlan is the default dry run: one line per pair plus the exact
// commands --apply would run. Nothing is created, copied or removed.
func printVolumePlan(pairs []volumePair, image string) {
	if len(pairs) == 0 {
		fmt.Println("localtrees: no encontré volúmenes del prefijo legado para migrar")
		return
	}
	fmt.Println("localtrees migrate-volumes: simulación (usá --apply para copiar)")
	for _, p := range pairs {
		line := p.Source + " → " + p.Target
		if p.Exists {
			line += " (ya existe, se omite)"
		}
		fmt.Println(line)
	}
	fmt.Println("comandos que correría --apply:")
	for _, p := range pairs {
		if p.Exists {
			continue
		}
		fmt.Printf("  docker volume create %s\n", p.Target)
		fmt.Printf("  docker run --rm -v %s:/from:ro -v %s:/to %s sh -c 'cp -a /from/. /to/'\n",
			p.Source, p.Target, image)
	}
}

// applyVolumePlan copies one pair at a time. It refuses before touching
// anything while a container mounts either side of a pair it will copy, never
// overwrites an existing target, cleans up a target it created when the copy
// fails, and stops at the first failure naming how many pairs were copied.
func applyVolumePlan(cl *docker.Client, pairs []volumePair, image string) error {
	for _, p := range pairs {
		if p.Exists {
			continue
		}
		for _, name := range []string{p.Source, p.Target} {
			inUse, err := cl.VolumeInUse(name)
			if err != nil {
				return err
			}
			if inUse {
				return fmt.Errorf("el volumen %s está en uso por un contenedor; bajá los stacks antes de --apply", name)
			}
		}
	}

	done := 0
	for _, p := range pairs {
		if p.Exists {
			continue
		}
		if err := cl.VolumeCreate(p.Target); err != nil {
			return fmt.Errorf("crear %s: %w (copiados antes: %d)", p.Target, err, done)
		}
		if err := cl.VolumeCopy(p.Source, p.Target, image); err != nil {
			copyErr := fmt.Errorf("copiar %s → %s: %w (copiados antes: %d)", p.Source, p.Target, err, done)
			if rmErr := cl.VolumeRemove(p.Target); rmErr != nil {
				return fmt.Errorf("%w; destino parcial %s: borralo con 'docker volume rm %s' antes de reintentar", copyErr, p.Target, p.Target)
			}
			return copyErr
		}
		done++
		fmt.Printf("%s → %s\n", p.Source, p.Target)
	}
	fmt.Printf("localtrees: copiados %d volúmenes\n", done)
	return nil
}
