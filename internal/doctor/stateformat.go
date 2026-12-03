package doctor

import "strings"

func StateFormatCheck(leftovers []string) Check {
	detail := "this machine is not set up for this version of terma, so nothing is recorded or sent"
	if len(leftovers) > 0 {
		detail += "; a previous terma's files are still here: " + strings.Join(leftovers, ", ")
	}
	return Check{Status: Fail, Detail: detail, Fix: "terma setup"}
}
