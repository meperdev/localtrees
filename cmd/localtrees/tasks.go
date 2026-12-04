package main

import (
	"errors"
	"flag"
	"fmt"
	"strings"
)

// exitCode carries a task's own exit status so scripting works the way it does
// with the bash CLI.
type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("la tarea salió con código %d", int(e)) }

func cmdTask(args []string) error {
	// Go's flag package stops at the first positional argument, so `task check
	// --path DIR` would lose the flag. Pull the bare id out first and parse the
	// rest, which makes both orders work.
	leading := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		leading = args[0]
		args = args[1:]
	}

	fs := flag.NewFlagSet("task", flag.ExitOnError)
	var c common
	addCommon(fs, &c)
	id := fs.String("id", "", "id de la tarea")
	if err := fs.Parse(args); err != nil {
		return err
	}

	taskID := *id
	if taskID == "" {
		taskID = leading
	}
	if taskID == "" && fs.NArg() > 0 {
		taskID = fs.Arg(0)
	}
	if taskID == "" {
		return errors.New("task: falta el id (mirá `localtrees tasks`)")
	}

	cl, err := ensureDaemon(&c)
	if err != nil {
		return err
	}
	path, err := c.targetPath()
	if err != nil {
		return err
	}

	res, err := cl.Task(path, taskID)
	if err != nil {
		return err
	}
	if res.Output != "" {
		fmt.Print(res.Output)
		if !strings.HasSuffix(res.Output, "\n") {
			fmt.Println()
		}
	}
	if res.Exit != 0 {
		return exitCode(res.Exit)
	}
	return nil
}

func cmdTasks(args []string) error {
	fs := flag.NewFlagSet("tasks", flag.ExitOnError)
	var c common
	addCommon(fs, &c)
	if err := fs.Parse(args); err != nil {
		return err
	}

	cl, err := ensureDaemon(&c)
	if err != nil {
		return err
	}
	path, err := c.targetPath()
	if err != nil {
		return err
	}
	inst, err := cl.Resolve(path)
	if err != nil {
		return err
	}
	if c.json {
		return encode(inst)
	}

	fmt.Printf("%s — tareas\n", inst.Project)
	if len(inst.Tasks) == 0 {
		fmt.Println("  (ninguna declarada)")
		return nil
	}
	for _, t := range inst.Tasks {
		label := t.Label
		if label == "" {
			label = t.Cmd
		}
		needs := ""
		if len(t.Needs) > 0 {
			needs = "  necesita: " + strings.Join(t.Needs, ",")
		}
		fmt.Printf("  %-12s %s%s\n", t.ID, label, needs)
	}
	return nil
}
