package slug

import (
	"regexp"
	"testing"
)

var slugRE = regexp.MustCompile("^[a-z0-9]([a-z0-9-]*[a-z0-9])?$")

func TestFrom(t *testing.T) {
	cases := map[string]string{
		"My Service":       "my-service",
		"  Hello__World  ": "hello-world",
		"API/v1 Gateway":   "api-v1-gateway",
		"---":              "fallback",
		"":                 "fallback",
		"Café App":         "caf-app",
	}
	for in, want := range cases {
		got := From(in, "fallback")
		if got != want {
			t.Errorf("From(%q)=%q want %q", in, got, want)
		}
		if len(got) > 32 || !slugRE.MatchString(got) {
			t.Errorf("From(%q) invalid slug %q", in, got)
		}
	}
	long := From("abcdefghijklmnopqrstuvwxyz0123456789-extra", "x")
	if len(long) > 32 || !slugRE.MatchString(long) {
		t.Errorf("long slug invalid: %q", long)
	}
}

func TestSuffix(t *testing.T) {
	got := Suffix("my-app")
	if len(got) > 32 || !slugRE.MatchString(got) || got[:7] != "my-app-" {
		t.Errorf("Suffix = %q", got)
	}
	if Suffix("my-app") == Suffix("my-app") {
		t.Error("suffixes should be random")
	}
	long := Suffix("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	if len(long) > 32 || !slugRE.MatchString(long) {
		t.Errorf("long Suffix invalid: %q", long)
	}
}
