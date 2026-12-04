package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"localtrees/internal/daemon"
)

// cmdUI opens the dashboard, the visual surface that does not depend on any
// desktop environment or status bar.
func cmdUI(args []string) error {
	fs := flag.NewFlagSet("ui", flag.ExitOnError)
	var c common
	addCommon(fs, &c)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if _, err := ensureDaemon(&c); err != nil {
		return err
	}

	u := publicURL(daemon.DashboardHost, c.port)
	fmt.Println(u)

	if err := tryOpen(u); err != nil {
		fmt.Fprintf(os.Stderr, "localtrees: abrí %s a mano (%v)\n", u, err)
	}
	return nil
}

// cmdSwitch rotates between live worktrees. fzf when present, a numbered
// prompt otherwise, so the tool works on a bare TTY with nothing installed.
func cmdSwitch(args []string) error {
	fs := flag.NewFlagSet("switch", flag.ExitOnError)
	var c common
	addCommon(fs, &c)
	printOnly := fs.Bool("print", false, "no abrir el navegador")
	list := fs.Bool("list", false, "solo listar los worktrees con URL")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cl, err := ensureDaemon(&c)
	if err != nil {
		return err
	}
	instances, err := cl.Instances()
	if err != nil {
		return err
	}

	lines, urls := switchChoices(instances)
	if len(lines) == 0 {
		return errors.New("no hay worktrees con URL: corré `localtrees up` en alguno")
	}
	if *list {
		for _, l := range lines {
			fmt.Println(l)
		}
		return nil
	}

	idx, err := pickChoice(lines)
	if err != nil {
		return err
	}
	u := urls[idx]
	fmt.Println(u)

	if !*printOnly {
		if err := tryOpen(u); err != nil {
			fmt.Fprintf(os.Stderr, "localtrees: abrí la URL a mano (%v)\n", err)
		}
	}
	return nil
}

// switchChoices renders one aligned line per live instance and returns the
// matching URLs by index.
func switchChoices(instances []daemon.Instance) ([]string, []string) {
	var lines, urls []string
	for _, inst := range instances {
		if inst.URL == "" {
			continue
		}
		tag := inst.Worktree
		if tag == "" {
			tag = "main"
		}
		up, total := 0, 0
		for _, s := range inst.Services {
			if s.URL == "" {
				continue
			}
			total++
			if s.State == "up" || s.State == "external" || s.State == "starting" {
				up++
			}
		}
		lines = append(lines, fmt.Sprintf("%-18s %-26s %d/%d  %s", inst.Project, tag, up, total, inst.URL))
		urls = append(urls, inst.URL)
	}
	return lines, urls
}

func pickChoice(lines []string) (int, error) {
	if _, err := exec.LookPath("fzf"); err == nil {
		cmd := exec.Command("fzf", "--height=14", "--reverse", "--no-info", "--prompt=worktree> ")
		cmd.Stdin = strings.NewReader(strings.Join(lines, "\n") + "\n")
		cmd.Stderr = os.Stderr
		out, err := cmd.Output()
		if err != nil {
			return -1, errors.New("selección cancelada")
		}
		sel := strings.TrimSpace(string(out))
		for i, l := range lines {
			if l == sel {
				return i, nil
			}
		}
		return -1, errors.New("selección inválida")
	}

	if !stdinIsTTY() {
		return -1, errors.New("no hay fzf ni terminal interactiva: usá `localtrees switch --list`")
	}

	fmt.Fprintln(os.Stderr, "Worktrees con URL:")
	for i, l := range lines {
		fmt.Fprintf(os.Stderr, "  %2d) %s\n", i+1, l)
	}
	fmt.Fprintf(os.Stderr, "> ")

	var n int
	if _, err := fmt.Fscan(os.Stdin, &n); err != nil {
		return -1, errors.New("no leí una opción")
	}
	if n < 1 || n > len(lines) {
		return -1, fmt.Errorf("opción fuera de rango: %d", n)
	}
	return n - 1, nil
}

func stdinIsTTY() bool {
	st, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return st.Mode()&os.ModeCharDevice != 0
}

// cmdBar emits the shape a status bar consumes: plain text by default, or
// waybar/polybar JSON. It is an adapter, not a dependency: the dashboard is
// the primary surface.
func cmdBar(args []string) error {
	fs := flag.NewFlagSet("bar", flag.ExitOnError)
	var c common
	addCommon(fs, &c)
	format := fs.String("format", "plain", "plain|waybar|json")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cl, err := ensureDaemon(&c)
	if err != nil {
		return err
	}
	instances, err := cl.Instances()
	if err != nil {
		return err
	}

	out, err := barPayload(instances, *format)
	if err != nil {
		return err
	}
	fmt.Println(out)
	return nil
}

type barOut struct {
	Text    string `json:"text"`
	Tooltip string `json:"tooltip"`
	Class   string `json:"class"`
}

func barPayload(instances []daemon.Instance, format string) (string, error) {
	up, total := 0, 0
	var live []daemon.Instance

	for _, inst := range instances {
		hasURL := false
		for _, s := range inst.Services {
			if s.URL == "" {
				continue
			}
			hasURL = true
			total++
			if s.State == "up" || s.State == "external" || s.State == "starting" {
				up++
			}
		}
		if hasURL {
			live = append(live, inst)
		}
	}

	class := "down"
	switch {
	case total == 0:
		class = "down"
	case up == total:
		class = "up"
	case up > 0:
		class = "partial"
	}

	switch format {
	case "waybar", "json":
		tip := fmt.Sprintf("%d/%d servicios arriba", up, total)
		for _, inst := range live {
			tag := inst.Worktree
			if tag == "" {
				tag = "main"
			} else {
				tag = inst.Project + "/" + tag
			}
			tip += "\n" + tag + "  " + inst.URL
		}
		raw, err := json.Marshal(barOut{
			Text:    "dev " + strconv.Itoa(up),
			Tooltip: tip,
			Class:   class,
		})
		if err != nil {
			return "", err
		}
		return string(raw), nil

	case "plain":
		return fmt.Sprintf("dev %d/%d", up, total), nil
	}

	return "", fmt.Errorf("formato desconocido: %q (plain|waybar|json)", format)
}

// tryOpen launches a browser without making it a hard requirement: a headless
// box has no xdg-open, and printing the URL is still useful.
func tryOpen(u string) error {
	if _, err := exec.LookPath("xdg-open"); err != nil {
		return errors.New("no encuentro xdg-open")
	}
	cmd := exec.Command("xdg-open", u)
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
