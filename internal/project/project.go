package project

import (
	"regexp"
	"strings"
)

var safeID = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

const maxIDLen = 128

func ValidID(id string) bool {
	return id != "" && len(id) <= maxIDLen && safeID.MatchString(id) && !strings.HasPrefix(id, ".")
}
