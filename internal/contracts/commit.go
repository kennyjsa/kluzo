package contracts

import "regexp"

var fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$|^[0-9a-f]{64}$`)

// IsFullCommitID says whether s is a full git commit id: 40 (SHA-1) or 64
// (SHA-256) lowercase hexadecimal digits. A branch, a tag or an abbreviated id
// is not.
func IsFullCommitID(s string) bool { return fullCommit.MatchString(s) }
