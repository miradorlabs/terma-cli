package refdiff

func Values(path []string, a, b any) []Change {
	var out []Change
	diffValue(path, a, b, &out)
	return out
}

func TextDiff(a, b string) (string, TextStats) {
	return unifiedDiff(a, b)
}
