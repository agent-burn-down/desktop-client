package api

import (
	"strings"
	"testing"
)

func TestSafeRepoRejectsPrivateValues(t *testing.T) {
	for name, in := range map[string]string{
		"posix path":            "/Users/jon/code/api",
		"owner and name":        "owner/api",
		"windows path":          `C:\Users\jon\api`,
		"unc path":              `\\server\share`,
		"drive relative":        "C:api",
		"home shorthand":        "~",
		"user home":             "~jon",
		"url with token":        "https://u:TOKEN@github.com/o/r?x=1",
		"scp remote":            "git@host:owner/repo",
		"scp without slash":     "git@host:repo",
		"userinfo":              "u:hunter2@host",
		"encoded slash":         "owner%2Fapi",
		"encoded backslash":     "c%5cusers",
		"double encoded":        "owner%252fapi",
		"newline":               "api\nsecond",
		"nul":                   "api\x00",
		"marker":                "api-key-rotator",
		"marker upper case":     "API_KEY",
		"marker split by space": "private   key",
		"bearer":                "Bearer abc123",
		"assignment":            "password=hunter2",
		"github token":          "ghp_" + strings.Repeat("a", 36),
		"oauth token":           "gho_" + strings.Repeat("a", 36),
		"fine grained token":    "github_pat_" + strings.Repeat("a", 22),
		"gitlab token":          "glpat-abc",
		"anthropic key":         "sk-ant-api03-abc",
		"openai key":            "my sk-" + strings.Repeat("A1", 24),
		"service account key":   "sk-svcacct-" + strings.Repeat("a", 40),
		"too long":              strings.Repeat("é", 241),
		"blank":                 " \t ",
	} {
		t.Run(name, func(t *testing.T) {
			if got := SafeRepo(&in); got != nil {
				t.Errorf("SafeRepo(%q) = %q, want nil", in, *got)
			}
		})
	}
}

func TestSafeRepoKeepsOrdinaryNames(t *testing.T) {
	for _, in := range []string{
		"api", "my project", "Jon's app (v2)", "next.js", ".dotfiles", "agent-burn-down",
		"проект-ü-日本", "100% done", "backup~", "notes@home", "Project: X", "v1.0: beta",
		"task-runner", "desk-internationalization_tools", "sk-translation-service-frontend",
		"keyboard", "tokenizer", strings.Repeat("é", 240),
	} {
		if got := SafeRepo(&in); got == nil || *got != in {
			t.Errorf("SafeRepo(%q) = %v, want it unchanged", in, got)
		}
	}
}

func TestSafeRepoTrimsAndAcceptsNil(t *testing.T) {
	padded := "  api  "
	if got := SafeRepo(&padded); got == nil || *got != "api" {
		t.Errorf("SafeRepo(%q) = %v, want api", padded, got)
	}
	if got := SafeRepo(nil); got != nil {
		t.Errorf("SafeRepo(nil) = %q, want nil", *got)
	}
}
