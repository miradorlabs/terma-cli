package output

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"unicode/utf8"

	"github.com/miradorlabs/terma-cli/internal/ui/style"

	"golang.org/x/term"
	"gopkg.in/yaml.v3"
)

type Format string

const (
	FormatTable Format = "table"
	FormatJSON  Format = "json"
	FormatYAML  Format = "yaml"
	FormatCSV   Format = "csv"
)

func AgentMode() bool { return style.AgentMode() }

func Interactive() bool {
	if AgentMode() {
		return false
	}
	return term.IsTerminal(int(os.Stdout.Fd()))
}

func Resolve(flag string) (Format, error) {
	switch strings.ToLower(strings.TrimSpace(flag)) {
	case "":
		if Interactive() {
			return FormatTable, nil
		}
		return FormatJSON, nil
	case "table":
		return FormatTable, nil
	case "json":
		return FormatJSON, nil
	case "yaml", "yml":
		return FormatYAML, nil
	case "csv":
		return FormatCSV, nil
	default:
		return "", fmt.Errorf("unknown output format %q (want table, json, yaml, or csv)", flag)
	}
}

type Table struct {
	Headers []string
	Rows    [][]string
}

func Render(w io.Writer, format Format, table Table, data any) error {
	switch format {
	case FormatJSON:
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(data)
	case FormatYAML:
		enc := yaml.NewEncoder(w)
		defer func() { _ = enc.Close() }()
		return enc.Encode(data)
	case FormatCSV:
		return renderCSV(w, table)
	default:
		return renderTable(w, table)
	}
}

func renderTable(w io.Writer, table Table) error {
	if len(table.Rows) == 0 {
		fmt.Fprintln(w, "No results.")
		return nil
	}
	tw := tabwriter.NewWriter(w, 0, 0, 3, ' ', 0)
	if len(table.Headers) > 0 {
		fmt.Fprintln(tw, strings.Join(sanitizeRow(table.Headers), "\t"))
	}
	for _, row := range table.Rows {
		fmt.Fprintln(tw, strings.Join(sanitizeRow(row), "\t"))
	}
	return tw.Flush()
}

func renderCSV(w io.Writer, table Table) error {
	cw := csv.NewWriter(w)
	if len(table.Headers) > 0 {
		if err := cw.Write(table.Headers); err != nil {
			return err
		}
	}
	if err := cw.WriteAll(table.Rows); err != nil {
		return err
	}
	cw.Flush()
	return cw.Error()
}

func KeyValues(w io.Writer, format Format, pairs [][2]string, data any) error {
	if format != FormatTable {
		rows := make([][]string, 0, len(pairs))
		for _, p := range pairs {
			rows = append(rows, []string{p[0], p[1]})
		}
		return Render(w, format, Table{Headers: []string{"field", "value"}, Rows: rows}, data)
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, p := range pairs {
		fmt.Fprintf(tw, "%s:\t%s\n", SanitizeTerminal(p[0]), SanitizeTerminal(p[1]))
	}
	return tw.Flush()
}

func Truncate(s string, limit int) string {
	if limit <= 1 || utf8.RuneCountInString(s) <= limit {
		return s
	}
	return string([]rune(s)[:limit-1]) + "…"
}

func SanitizeTerminal(s string) string {
	if !strings.ContainsFunc(s, isControlRune) {
		return s
	}
	return strings.Map(func(r rune) rune {
		if isControlRune(r) {
			return -1
		}
		return r
	}, s)
}

func isControlRune(r rune) bool {
	return r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f)
}

func sanitizeRow(cells []string) []string {
	out := make([]string, len(cells))
	for i, c := range cells {
		out[i] = SanitizeTerminal(c)
	}
	return out
}

func TildePath(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}
	if path == home {
		return "~"
	}
	if strings.HasPrefix(path, home+string(os.PathSeparator)) {
		return "~" + path[len(home):]
	}
	return path
}

func And(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}
