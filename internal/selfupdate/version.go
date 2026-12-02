package selfupdate

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var releaseVersion = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)
var describeVersion = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+.*-[0-9]+-g[0-9a-f]{7,40}(?:-dirty)?$`)

// IsRelease reports whether version is a numbered release, not a source, dirty or snapshot build.
func IsRelease(version string) bool {
	parts := releaseVersion.FindStringSubmatch(version)
	if parts == nil || describeVersion.MatchString(version) || strings.Contains(version, "-next") || strings.HasSuffix(version, "-dirty") {
		return false
	}
	for part := range strings.SplitSeq(parts[4], ".") {
		if numericIdentifier(part) && len(part) > 1 && part[0] == '0' {
			return false
		}
	}
	return true
}

// Newer reports whether candidate is a later release than current, prereleases included.
func Newer(current, candidate string) bool {
	if !IsRelease(current) || !IsRelease(candidate) {
		return false
	}
	a, b := releaseVersion.FindStringSubmatch(candidate), releaseVersion.FindStringSubmatch(current)
	for i := 1; i <= 3; i++ {
		if d := compareNumber(a[i], b[i]); d != 0 {
			return d > 0
		}
	}
	if a[4] == b[4] {
		return false
	}
	if a[4] == "" {
		return true
	}
	if b[4] == "" {
		return false
	}
	aa, bb := strings.Split(a[4], "."), strings.Split(b[4], ".")
	for i := 0; i < len(aa) && i < len(bb); i++ {
		if aa[i] == bb[i] {
			continue
		}
		an, bn := numericIdentifier(aa[i]), numericIdentifier(bb[i])
		if an && bn {
			return compareNumber(aa[i], bb[i]) > 0
		}
		if an {
			return false
		}
		if bn {
			return true
		}
		return aa[i] > bb[i]
	}
	return len(aa) > len(bb)
}

// Line is version's release line, its major.minor ("0.3"), or "" when version names none.
// terma updates itself only within the line it runs: a later minor or major version is not
// compatible with this one, so neither an automatic update nor `terma update` installs it.
func Line(version string) string {
	parts := releaseVersion.FindStringSubmatch(version)
	if parts == nil {
		return ""
	}
	return parts[1] + "." + parts[2]
}

// InLine reports whether candidate is a stable release, with no prerelease part, of line.
func InLine(line, candidate string) bool {
	parts := releaseVersion.FindStringSubmatch(candidate)
	return line != "" && IsRelease(candidate) && parts[4] == "" && parts[1]+"."+parts[2] == line
}

// nextPatch is the release after version in its line (0.3.2 → 0.3.3), "" for none.
func nextPatch(version string) string {
	parts := releaseVersion.FindStringSubmatch(version)
	if parts == nil {
		return ""
	}
	patch, err := strconv.Atoi(parts[3])
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%s.%s.%d", parts[1], parts[2], patch+1)
}

// SoakTime is how long a minor or major release has been published before terma installs
// it by itself, so one that breaks can be pulled before it reaches every machine. A patch
// release installs at once, and `terma update` never waits.
const SoakTime = 24 * time.Hour

// Soaking reports whether candidate, published at published, still waits before replacing
// current automatically: a new minor or major version published less than SoakTime ago, or
// at a time unknown.
func Soaking(current, candidate string, published, now time.Time) bool {
	a, b := releaseVersion.FindStringSubmatch(current), releaseVersion.FindStringSubmatch(candidate)
	if a == nil || b == nil || a[1] == b[1] && a[2] == b[2] {
		return false
	}
	return published.IsZero() || now.Sub(published) < SoakTime
}

func compareNumber(a, b string) int {
	if len(a) != len(b) {
		if len(a) > len(b) {
			return 1
		}
		return -1
	}
	return strings.Compare(a, b)
}

func numericIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
