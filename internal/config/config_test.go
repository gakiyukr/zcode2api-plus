package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHighestEngineVersion(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{
		"windows-x86_64/3.19.1",
		"windows-x86_64/4.2.0",
		"windows-x86_64/4.2.1",
		"darwin-arm64/4.10.0",
		"linux-x64/not-a-version",
	} {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(rel)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if got := highestEngineVersion(root); got != "4.10.0" {
		t.Fatalf("應取最高語意版本 4.10.0，實際 %q", got)
	}
	if got := highestEngineVersion(filepath.Join(root, "missing")); got != "" {
		t.Fatalf("目錄不存在應回空串，實際 %q", got)
	}
}

func TestResolveClientVersionEnvPrecedence(t *testing.T) {
	t.Setenv("ZCODE_CLIENT_VERSION", "9.9.9")
	t.Setenv("ZCODE_APP_VERSION", "8.8.8")
	if got := resolveClientVersion(); got != "9.9.9" {
		t.Fatalf("ZCODE_CLIENT_VERSION 應優先，實際 %q", got)
	}
	t.Setenv("ZCODE_CLIENT_VERSION", "")
	if got := resolveClientVersion(); got != "8.8.8" {
		t.Fatalf("ZCODE_APP_VERSION 應作為別名生效，實際 %q", got)
	}
}

func TestSemverNewer(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"4.2.1", "4.2.0", true},
		{"4.2.0", "4.2.1", false},
		{"4.2.1", "4.2.1", false},
		{"4.10.0", "4.9.9", true},
		{"5.0.0", "4.99.99", true},
		{"bad", "4.2.1", false},
	}
	for _, c := range cases {
		if got := semverNewer(c.a, c.b); got != c.want {
			t.Errorf("semverNewer(%q, %q)=%v, want %v", c.a, c.b, got, c.want)
		}
	}
}
