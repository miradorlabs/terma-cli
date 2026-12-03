package refdiff

import (
	"cmp"
	"strings"
)

func VersionLess(a, b string) bool { return VersionCompare(a, b) < 0 }

func VersionCompare(a, b string) int {
	amain, abuild, _ := strings.Cut(a, "+")
	bmain, bbuild, _ := strings.Cut(b, "+")
	arel, apre, apreOK := strings.Cut(amain, "-")
	brel, bpre, bpreOK := strings.Cut(bmain, "-")
	if c := compareRelease(arel, brel); c != 0 {
		return c
	}
	switch {
	case apreOK && !bpreOK:
		return -1
	case !apreOK && bpreOK:
		return 1
	}
	if c := compareIdentifiers(apre, bpre); c != 0 {
		return c
	}
	if c := compareIdentifiers(abuild, bbuild); c != 0 {
		return c
	}
	return cmp.Compare(a, b)
}

func compareRelease(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := range max(len(as), len(bs)) {
		x, y := "0", "0"
		if i < len(as) && as[i] != "" {
			x = as[i]
		}
		if i < len(bs) && bs[i] != "" {
			y = bs[i]
		}
		if c := compareIdentifier(x, y); c != 0 {
			return c
		}
	}
	return 0
}

func compareIdentifiers(a, b string) int {
	var as, bs []string
	if a != "" {
		as = strings.Split(a, ".")
	}
	if b != "" {
		bs = strings.Split(b, ".")
	}
	for i := range min(len(as), len(bs)) {
		if c := compareIdentifier(as[i], bs[i]); c != 0 {
			return c
		}
	}
	return cmp.Compare(len(as), len(bs))
}

func compareIdentifier(a, b string) int {
	an, bn := numeric(a), numeric(b)
	switch {
	case an && bn:
		a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
		if c := cmp.Compare(len(a), len(b)); c != 0 {
			return c
		}
		return cmp.Compare(a, b)
	case an:
		return -1
	case bn:
		return 1
	}
	return cmp.Compare(a, b)
}

func numeric(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}
