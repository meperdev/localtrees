// Package docker wraps the docker CLI the way localtrees needs it: one isolated
// compose project per localtrees project, so two stacks never share a container
// name, a network or a volume by accident.
package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// goos is a seam for tests; production reads runtime.GOOS once.
var goos = runtime.GOOS

// Every docker invocation is bounded. Probes are read-only and must answer
// fast; compose up can build images and boot a database, and down may need to
// stop the containers first.
var (
	probeTimeout  = 5 * time.Second
	configTimeout = 30 * time.Second
	detectTimeout = 5 * time.Second
	upTimeout     = 30 * time.Minute
	downTimeout   = 2 * time.Minute

	// detectRetry is how long a failed detection is cached before retrying.
	// A success is cached for the process lifetime.
	detectRetry = 30 * time.Second

	composeUpWarn sync.Once
)

// composeUpTimeoutEnv overrides the compose up deadline. "0" disables it.
const composeUpTimeoutEnv = "LOCALTREES_COMPOSE_UP_TIMEOUT"

// composeUpTimeout parses the override; "" or an invalid value uses the
// default, and "0" means no deadline at all.
func composeUpTimeout(env string) time.Duration {
	if env == "" {
		return upTimeout
	}
	d, err := time.ParseDuration(env)
	if err != nil {
		return upTimeout
	}
	return d
}

// resolveComposeUpTimeout reads the override at call time and warns once when
// it is invalid.
func resolveComposeUpTimeout() time.Duration {
	env := os.Getenv(composeUpTimeoutEnv)
	if _, err := time.ParseDuration(env); env != "" && err != nil {
		composeUpWarn.Do(func() {
			fmt.Fprintf(os.Stderr, "localtrees: ignoring %s=%q (invalid duration)\n", composeUpTimeoutEnv, env)
		})
	}
	return composeUpTimeout(env)
}

// Client runs docker, escalating through `sudo -n` when the socket denies the
// current user. It never prompts: a daemon has no terminal, and a dialog
// opened from a background process is a hang.
type Client struct {
	mu       sync.Mutex
	resolved bool
	at       time.Time
	prefix   []string
	err      error
}

// Detect returns a client usable from this process.
func Detect() *Client { return &Client{} }

func (c *Client) resolve() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.resolved {
		// A working docker is cached forever. A failure is retried after
		// detectRetry so starting docker later recovers without a restart.
		if c.err == nil || time.Since(c.at) < detectRetry {
			return
		}
	}

	c.prefix, c.err = nil, nil
	switch {
	case c.probe("docker", "info"):
		c.prefix = []string{"docker"}
	case goos == "linux" && c.probe("sudo", "-n", "docker", "info"):
		c.prefix = []string{"sudo", "-n", "docker"}
	default:
		if goos == "linux" {
			c.err = errors.New("docker is not responding and `sudo -n docker` is not either: add your user to the docker group")
		} else {
			c.err = errors.New("docker is not responding: is Docker Desktop running?")
		}
	}
	c.resolved = true
	c.at = time.Now()
}

// probe runs one detection command with the detection deadline, separate from
// the read-only probe budget so a slow daemon handshake does not shrink it.
func (c *Client) probe(name string, args ...string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), detectTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = time.Second
	return cmd.Run() == nil
}

// Available reports why docker cannot be used, when it cannot.
func (c *Client) Available() error {
	c.resolve()
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *Client) run(timeout time.Duration, dir string, args ...string) (string, error) {
	c.resolve()
	c.mu.Lock()
	prefix := append([]string{}, c.prefix...)
	cErr := c.err
	c.mu.Unlock()
	if cErr != nil {
		return "", cErr
	}

	bin := prefix[0]
	argv := append(append([]string{}, prefix[1:]...), args...)
	ctx := context.Background()
	cancel := func() {}
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, argv...)
	cmd.Dir = dir
	cmd.WaitDelay = time.Second

	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("docker %s timed out after %s", subcommand(args), timeout)
		}
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("docker %s: %s", strings.Join(args, " "), msg)
	}
	return out.String(), nil
}

// subcommand names the docker or compose command for a timeout error, so the
// message says what hung instead of dumping the whole argv.
func subcommand(args []string) string {
	for _, a := range args {
		switch a {
		case "up", "down", "ps", "config":
			return a
		}
	}
	if len(args) > 0 {
		return args[0]
	}
	return "command"
}

// Config reads a compose file and returns its normalised JSON form. This does
// not talk to the daemon, so it works before docker access is granted.
func (c *Client) Config(dir, file string) (map[string]any, error) {
	out, err := c.run(configTimeout, dir, "compose", "-f", file, "config", "--format", "json")
	if err != nil {
		return nil, err
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, fmt.Errorf("compose config for %s is not JSON: %w", file, err)
	}
	return raw, nil
}

// Isolate rewrites a normalised compose document so it can live next to other
// stacks: its own project name, no fixed container_name, the declared port on
// the selected service, and namespaced volumes and networks.
//
// It returns the compose service key that matches the localtrees service.
func Isolate(raw map[string]any, projectName, containerName string, port int) (map[string]any, string, error) {
	services, ok := raw["services"].(map[string]any)
	if !ok || len(services) == 0 {
		return nil, "", errors.New("the compose file declares no services")
	}

	selected := ""
	if containerName != "" {
		for name, v := range services {
			svc, _ := v.(map[string]any)
			if got, _ := svc["container_name"].(string); got == containerName {
				selected = name
				break
			}
		}
		if selected == "" {
			return nil, "", fmt.Errorf("container %q is not in the compose file", containerName)
		}
	} else if len(services) == 1 {
		for name := range services {
			selected = name
		}
	} else {
		return nil, "", errors.New("the compose file has several services: declare 'container'")
	}

	raw["name"] = projectName

	for name, v := range services {
		svc, ok := v.(map[string]any)
		if !ok {
			continue
		}
		delete(svc, "container_name")
		if name != selected {
			continue
		}
		if port > 0 {
			if ports, ok := svc["ports"].([]any); ok && len(ports) > 0 {
				if first, ok := ports[0].(map[string]any); ok {
					first["published"] = strconv.Itoa(port)
					// Docker Desktop on macOS publishes on 0.0.0.0 by default,
					// which would expose the database to the LAN. Pin the port
					// we rewrite to loopback unless the compose file already
					// chose a host IP.
					if ip, _ := first["host_ip"].(string); ip == "" {
						first["host_ip"] = "127.0.0.1"
					}
				}
			}
		}
	}

	namespace(raw, "volumes", projectName)
	namespace(raw, "networks", projectName)

	return raw, selected, nil
}

// namespace prefixes the compose-managed volume/network names so two localtrees
// projects never share storage. External resources keep their own name.
func namespace(raw map[string]any, key, projectName string) {
	block, ok := raw[key].(map[string]any)
	if !ok {
		return
	}
	for name, v := range block {
		entry, ok := v.(map[string]any)
		if !ok {
			continue
		}
		if ext, present := entry["external"]; present && ext != nil && ext != false {
			continue
		}
		entry["name"] = VolumeName(projectName, name)
	}
}

// composeProjectNameWithPrefix sanitizes a project id the way every compose
// project name is built. The prefix is the only difference between the current
// name and the legacy `devstack-*` one migrate-volumes reads.
func composeProjectNameWithPrefix(prefix, id string) string {
	clean := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		case r >= 'A' && r <= 'Z':
			return r - 'A' + 'a'
		}
		return '-'
	}, id)
	clean = strings.Trim(clean, "-")
	if clean == "" {
		clean = "project"
	}
	return prefix + "-" + clean
}

// ComposeProjectName is the compose project for a localtrees project id.
func ComposeProjectName(id string) string {
	return composeProjectNameWithPrefix("localtrees", id)
}

// ComposeProjectNameWithPrefix exposes the shared sanitizer to the legacy
// migration, which reads `devstack-<id>` while keeping the same rules.
func ComposeProjectNameWithPrefix(prefix, id string) string {
	return composeProjectNameWithPrefix(prefix, id)
}

// VolumeName is the name Isolate gives a compose-managed top-level volume. It
// is the single source for the migration target: never re-derive it elsewhere.
func VolumeName(projectName, volume string) string {
	return projectName + "_" + volume
}

// Up starts the isolated compose project.
func (c *Client) Up(dir, generated, projectName string) error {
	_, err := c.run(resolveComposeUpTimeout(), dir, "compose", "-p", projectName, "-f", generated, "up", "-d")
	return err
}

// Down stops the isolated compose project.
func (c *Client) Down(dir, generated, projectName string) error {
	_, err := c.run(downTimeout, dir, "compose", "-p", projectName, "-f", generated, "down")
	return err
}

// Running reports whether the compose service has a live container.
func (c *Client) Running(dir, generated, projectName, service string) (bool, error) {
	out, err := c.run(probeTimeout, dir, "compose", "-p", projectName, "-f", generated, "ps", "-q", service)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) != "", nil
}

// Volumes lists every docker volume name. The migration filters it by the
// legacy compose prefix; it never guesses a volume that docker did not report.
func (c *Client) Volumes() ([]string, error) {
	out, err := c.run(probeTimeout, "", "volume", "ls", "--format", "{{.Name}}")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			names = append(names, line)
		}
	}
	return names, nil
}

// VolumeCreate creates an empty volume. It fails when the name already exists,
// which is the guard that keeps a migration from overwriting a live target.
func (c *Client) VolumeCreate(name string) error {
	_, err := c.run(configTimeout, "", "volume", "create", name)
	return err
}

// VolumeInUse reports whether any container, running or stopped, mounts the
// volume. The migration refuses to copy while a stack holds either side.
func (c *Client) VolumeInUse(name string) (bool, error) {
	out, err := c.run(probeTimeout, "", "ps", "-a", "-q", "--filter", "volume="+name)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) != "", nil
}

// VolumeRemove deletes a volume. The migration calls it only to clean up a
// target it created in this run after a failed copy; never on a source or a
// pre-existing target.
func (c *Client) VolumeRemove(name string) error {
	_, err := c.run(configTimeout, "", "volume", "rm", name)
	return err
}

// VolumeCopy copies the contents of src into the already-created dst through a
// throwaway container, mounting the source read-only so it can never be
// modified. It uses the compose up budget: a database volume takes time.
func (c *Client) VolumeCopy(src, dst, image string) error {
	_, err := c.run(upTimeout, "", "run", "--rm",
		"-v", src+":/from:ro",
		"-v", dst+":/to",
		image, "sh", "-c", "cp -a /from/. /to/")
	return err
}
