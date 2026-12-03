package router

import "testing"

func TestSlug(t *testing.T) {
	cases := map[string]string{
		"meperpos":               "meperpos",
		"MeperPOS":               "meperpos",
		"fix/login":              "fix-login",
		"feature/foo_bar":        "feature-foo-bar",
		"  spaces  around  ":     "spaces-around",
		"feat//double--dash":     "feat-double-dash",
		"-leading-and-trailing-": "leading-and-trailing",
		"":                       "worktree",
		"///":                    "worktree",
		"v2.1":                   "v2-1",
	}
	for in, want := range cases {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSlugTruncates(t *testing.T) {
	long := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	got := Slug(long)
	if len(got) != 40 {
		t.Fatalf("len = %d, want 40: %q", len(got), got)
	}
	if got[len(got)-1] == '-' {
		t.Fatalf("truncated slug keeps a trailing dash: %q", got)
	}
}

func TestHostOrder(t *testing.T) {
	cases := []struct {
		parts []string
		want  string
	}{
		{[]string{"meperpos"}, "meperpos.localhost"},
		{[]string{"api", "meperpos"}, "api.meperpos.localhost"},
		{[]string{"api", "fix-login", "meperpos"}, "api.fix-login.meperpos.localhost"},
		{[]string{"", "api", "", "meperpos"}, "api.meperpos.localhost"},
	}
	for _, c := range cases {
		if got := Host(c.parts...); got != c.want {
			t.Errorf("Host(%q) = %q, want %q", c.parts, got, c.want)
		}
	}
}

func TestNormalizeHost(t *testing.T) {
	cases := map[string]string{
		"meperpos.localhost":       "meperpos.localhost",
		"MeperPOS.LocalHost:7080":  "meperpos.localhost",
		"meperpos.localhost.":      "meperpos.localhost",
		" api.meperpos.localhost ": "api.meperpos.localhost",
	}
	for in, want := range cases {
		if got := NormalizeHost(in); got != want {
			t.Errorf("NormalizeHost(%q) = %q, want %q", in, got, want)
		}
	}
}
