package router

import "strings"

// Slug normalises a git branch, a project id or a service id into a single
// DNS-safe label: lowercase, a-z0-9 kept, every other run collapsed into one
// dash, so "feature/fix_login" and "Fix Login" both become "fix-login".
func Slug(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		default:
			if !dash && b.Len() > 0 {
				b.WriteByte('-')
				dash = true
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 40 {
		out = strings.TrimRight(out[:40], "-")
	}
	if out == "" {
		return "worktree"
	}
	return out
}

// Host builds a routing hostname from the most specific part to the least:
// Host("api", "fix-login", "meperpos") -> "api.fix-login.meperpos.localhost".
// The *.localhost TLD resolves to loopback in Chrome, Firefox and Safari
// without touching DNS, /etc/hosts or a resolver.
func Host(parts ...string) string {
	clean := make([]string, 0, len(parts)+1)
	for _, p := range parts {
		if p == "" {
			continue
		}
		clean = append(clean, Slug(p))
	}
	clean = append(clean, "localhost")
	return strings.Join(clean, ".")
}
