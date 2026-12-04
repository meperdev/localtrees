// Package docker wraps the docker CLI the way localtrees needs it: one isolated
// compose project per localtrees project, so two stacks never share a container
// name, a network or a volume by accident.
package docker

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"
)

// Client runs docker, escalating through `sudo -n` when the socket denies the
// current user. It never prompts: a daemon has no terminal, and a dialog
// opened from a background process is a hang.
type Client struct {
	once   sync.Once
	prefix []string
	err    error
}

// Detect returns a client usable from this process.
func Detect() *Client { return &Client{} }

func (c *Client) resolve() {
	c.once.Do(func() {
		if _, err := exec.Command("docker", "info").Output(); err == nil {
			c.prefix = []string{"docker"}
			return
		}
		if _, err := exec.Command("sudo", "-n", "docker", "info").Output(); err == nil {
			c.prefix = []string{"sudo", "-n", "docker"}
			return
		}
		c.err = errors.New("docker is not responding and `sudo -n docker` is not either: add your user to the docker group")
	})
}

// Available reports why docker cannot be used, when it cannot.
func (c *Client) Available() error {
	c.resolve()
	return c.err
}

func (c *Client) run(dir string, args ...string) (string, error) {
	c.resolve()
	if c.err != nil {
		return "", c.err
	}

	bin := c.prefix[0]
	argv := append(append([]string{}, c.prefix[1:]...), args...)
	cmd := exec.Command(bin, argv...)
	cmd.Dir = dir

	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("docker %s: %s", strings.Join(args, " "), msg)
	}
	return out.String(), nil
}

// Config reads a compose file and returns its normalised JSON form. This does
// not talk to the daemon, so it works before docker access is granted.
func (c *Client) Config(dir, file string) (map[string]any, error) {
	out, err := c.run(dir, "compose", "-f", file, "config", "--format", "json")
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
		entry["name"] = projectName + "_" + name
	}
}

// ComposeProjectName is the compose project for a localtrees project id.
func ComposeProjectName(id string) string {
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
	return "localtrees-" + clean
}

// Up starts the isolated compose project.
func (c *Client) Up(dir, generated, projectName string) error {
	_, err := c.run(dir, "compose", "-p", projectName, "-f", generated, "up", "-d")
	return err
}

// Down stops the isolated compose project.
func (c *Client) Down(dir, generated, projectName string) error {
	_, err := c.run(dir, "compose", "-p", projectName, "-f", generated, "down")
	return err
}

// Running reports whether the compose service has a live container.
func (c *Client) Running(dir, generated, projectName, service string) (bool, error) {
	out, err := c.run(dir, "compose", "-p", projectName, "-f", generated, "ps", "-q", service)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) != "", nil
}
