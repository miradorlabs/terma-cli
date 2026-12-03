package doctor

import "strings"

func LeftoversCheck(paths []string) Check {
	return Check{
		Status: Warn,
		Detail: "a previous terma left files this version does not read: " + strings.Join(paths, ", "),
		Fix:    "terma setup",
	}
}
