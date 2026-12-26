package api

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxRepoRunes is the longest repo the API accepts. A longer one fails the
// whole batch.
const maxRepoRunes = 240

// privateRepoMarkers are the backend's _PRIVATE_TEXT_MARKERS that can occur
// without a path separator, which rules out the rest, plus two token prefixes.
// The API rejects a whole session batch over one of them.
var privateRepoMarkers = []string{
	"-----begin ", "api_key", "api-key", "secret=", "token=", "password=",
	"authorization:", "bearer ", "client_secret", "aws_access_key_id",
	"aws_secret_access_key", "private key", "ghp_", "sk-proj-", "sk-ant-", "glpat-",
}

// privateRepoShape matches what has no path separator but is still a location
// or a credential: a drive or home shorthand, user@host: and user:password@
// forms, encoded separators, and access tokens. Tokens need a long tail so that
// names such as "task-runner" pass.
var privateRepoShape = regexp.MustCompile(`(?i)^[a-z]:|^~|[^\s@]@[^\s@:]+:|:[^\s:@]*@[^\s@]|` +
	`%(25)*(2f|5c)|` +
	`(^|[^a-z0-9])(gh[pousr]_[a-z0-9]{16}|github_pat_\w{16}|sk-(svcacct-)?[a-z0-9_]{20})`)

// SafeRepo returns repo trimmed, or nil when it must not be uploaded: it is
// empty, too long, or looks like a path, URL or credential.
func SafeRepo(repo *string) *string {
	if repo == nil {
		return nil
	}
	s := strings.TrimSpace(*repo)
	if s == "" || utf8.RuneCountInString(s) > maxRepoRunes || isPrivateRepo(s) {
		return nil
	}
	return &s
}

func isPrivateRepo(s string) bool {
	if strings.ContainsAny(s, `/\`) || strings.ContainsFunc(s, unicode.IsControl) ||
		privateRepoShape.MatchString(s) {
		return true
	}
	// The API collapses whitespace before it looks for markers.
	folded := strings.ToLower(strings.Join(strings.Fields(s), " "))
	return slices.ContainsFunc(privateRepoMarkers, func(marker string) bool {
		return strings.Contains(folded, marker)
	})
}
