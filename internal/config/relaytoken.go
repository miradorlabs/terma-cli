package config

import "regexp"

var relayToken = regexp.MustCompile(`^[0-9a-f]{48}$`)

// ValidRelayToken reports whether token is one setup generates: 24 random bytes in hex, in
// every release since 0.2.0. Anything else, an empty or damaged one included, says nothing
// about whose a file that holds it is.
func ValidRelayToken(token string) bool { return relayToken.MatchString(token) }
