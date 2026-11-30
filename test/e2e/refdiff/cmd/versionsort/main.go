package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/e2e/refdiff"
)

func main() {
	unique := flag.Bool("u", false, "print each version once")
	flag.Parse()
	if err := sortVersions(os.Stdin, os.Stdout, *unique); err != nil {
		fmt.Fprintln(os.Stderr, "versionsort:", err)
		os.Exit(1)
	}
}

func sortVersions(r io.Reader, w io.Writer, unique bool) error {
	var vs []string
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		if v := strings.TrimSpace(sc.Text()); v != "" {
			vs = append(vs, v)
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	slices.SortStableFunc(vs, refdiff.VersionCompare)
	if unique {
		vs = slices.Compact(vs)
	}
	bw := bufio.NewWriter(w)
	for _, v := range vs {
		fmt.Fprintln(bw, v)
	}
	return bw.Flush()
}
