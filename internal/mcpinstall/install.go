package mcpinstall

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/tailscale/hujson"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

const (
	InstallSchemaVersion = 1

	StatusInstalled        = "installed"
	StatusAlreadyInstalled = "already_installed"

	newFileMode fs.FileMode = 0o600
	tomlTable               = "mcp_servers"
)

var urlFields = []string{"url", "serverUrl", "httpUrl", "server_url", "http_url"}

type Target struct {
	Agent          string
	Install        *agents.MCPInstallTarget
	Writable       bool
	ReadOnlyReason string
}

type Request struct {
	Name    string
	URL     string
	Targets []Target
}

type InstalledTarget struct {
	Agent  string `json:"agent"`
	Path   string `json:"path"`
	Status string `json:"status"`
	SignIn string `json:"sign_in"`
}

type Response struct {
	SchemaVersion int               `json:"schema_version"`
	Server        string            `json:"server"`
	URL           string            `json:"url"`
	Installed     []InstalledTarget `json:"installed"`
}

type plan struct {
	target    Target
	path      string
	writePath string
	raw       []byte
	existed   bool
	data      []byte
	mode      fs.FileMode
}

var (
	errDifferentServer = errors.New("a different MCP server holds the name")
	utf8BOM            = []byte{0xEF, 0xBB, 0xBF}
	serverShapeKeys    = []string{"type", "command", "url"}
)

func Install(req Request) (Response, error) {
	if len(req.Targets) == 0 {
		return Response{}, errors.New("select at least one agent with --agent")
	}
	plans := make([]plan, 0, len(req.Targets))
	for _, t := range req.Targets {
		p, err := prepare(t, req.Name, req.URL)
		if err != nil {
			return Response{}, err
		}
		plans = append(plans, p)
	}
	res := Response{SchemaVersion: InstallSchemaVersion, Server: req.Name, URL: req.URL, Installed: make([]InstalledTarget, 0, len(plans))}
	var written []string
	for _, p := range plans {
		status := StatusAlreadyInstalled
		if p.data != nil {
			if err := p.write(); err != nil {
				err = fmt.Errorf("%s: %s: %w", p.target.Agent, output.TildePath(p.path), err)
				if len(written) > 0 {
					err = fmt.Errorf("%w (already updated: %s)", err, strings.Join(written, ", "))
				}
				return Response{}, err
			}
			written = append(written, output.TildePath(p.path))
			status = StatusInstalled
		}
		res.Installed = append(res.Installed, InstalledTarget{
			Agent:  p.target.Agent,
			Path:   output.TildePath(p.path),
			Status: status,
			SignIn: strings.ReplaceAll(p.target.Install.SignIn, "{name}", req.Name),
		})
	}
	return res, nil
}

func (p plan) write() error {
	current, err := os.ReadFile(p.writePath)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if p.existed {
			return errors.New("the file was removed while the server was being added; retry")
		}
	case err != nil:
		return fmt.Errorf("read: %w", err)
	case !p.existed || !bytes.Equal(current, p.raw):
		return errors.New("the file changed while the server was being added; retry")
	}
	if err := config.WriteExternalFile(p.path, p.writePath, p.data, p.mode); err != nil {
		return fmt.Errorf("write: %w", err)
	}
	return nil
}

func planFor(raw []byte, target *agents.MCPInstallTarget, name, serverURL string) ([]byte, error) {
	body, hadBOM := bytes.CutPrefix(raw, utf8BOM)
	var (
		out []byte
		err error
	)
	switch target.Format {
	case agents.MCPInstallFormatJSON:
		out, err = planJSON(body, target, name, serverURL)
	case agents.MCPInstallFormatTOML:
		out, err = planTOML(body, target, name, serverURL)
	default:
		err = errors.New("installing MCP servers is not supported for this agent")
	}
	if err != nil || out == nil || !hadBOM {
		return out, err
	}
	return append(bytes.Clone(utf8BOM), out...), nil
}

func prepare(t Target, name, serverURL string) (plan, error) {
	if t.Install == nil || strings.TrimSpace(t.Install.Path) == "" {
		return plan{}, fmt.Errorf("%s: installing MCP servers is not supported for this agent", t.Agent)
	}
	if !t.Writable {
		reason := t.ReadOnlyReason
		if reason == "" {
			reason = "its MCP configuration is read-only"
		}
		return plan{}, fmt.Errorf("%s: %s", t.Agent, reason)
	}
	path := t.Install.Path
	display := output.TildePath(path)
	writePath, _, err := config.ResolveWritePath(path)
	if err != nil {
		return plan{}, fmt.Errorf("%s: %w", t.Agent, err)
	}
	p := plan{target: t, path: path, writePath: writePath, mode: newFileMode}
	raw, err := os.ReadFile(writePath)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return plan{}, fmt.Errorf("%s: read %s: %w", t.Agent, display, err)
	default:
		p.raw, p.existed = raw, true
		if info, statErr := os.Stat(writePath); statErr == nil {
			p.mode = info.Mode().Perm()
		}
	}
	out, err := planFor(raw, t.Install, name, serverURL)
	if err != nil {
		return plan{}, fmt.Errorf("%s: %s: %w", t.Agent, display, err)
	}
	p.data = out
	if out == nil {
		return p, nil
	}
	for _, other := range t.Install.OtherPaths {
		otherRaw, readErr := os.ReadFile(other)
		if readErr != nil {
			continue
		}
		switch otherOut, otherErr := planFor(otherRaw, t.Install, name, serverURL); {
		case errors.Is(otherErr, errDifferentServer):
			return plan{}, fmt.Errorf("%s: %s: %w", t.Agent, output.TildePath(other), otherErr)
		case otherErr == nil && otherOut == nil:
			p.path, p.data = other, nil
			return p, nil
		}
	}
	return p, nil
}

func errDifferent(name string) error {
	return fmt.Errorf("%w %q; remove it, then retry (nothing was written)", errDifferentServer, name)
}

func sameServer(existing any, serverURL string) bool {
	m, ok := existing.(map[string]any)
	if !ok {
		return false
	}
	for _, f := range urlFields {
		if s, ok := m[f].(string); ok && strings.TrimRight(strings.TrimSpace(s), "/") == strings.TrimRight(serverURL, "/") {
			return true
		}
	}
	return false
}

func entryFor(target *agents.MCPInstallTarget, serverURL string) map[string]any {
	entry := map[string]any{target.URLField: serverURL}
	for k, v := range target.Extra {
		entry[k] = v
	}
	return entry
}

func planJSON(raw []byte, target *agents.MCPInstallTarget, name, serverURL string) ([]byte, error) {
	text := raw
	if len(bytes.TrimSpace(text)) == 0 {
		text = []byte("{}\n")
	}
	root, err := hujson.Parse(text)
	if err != nil {
		return nil, fmt.Errorf("not valid JSON: %w (fix or move the file, then retry)", err)
	}
	obj, ok := root.Value.(*hujson.Object)
	if !ok {
		return nil, errors.New("expected a JSON object (fix or move the file, then retry)")
	}
	style := styleOf(obj)
	depth := 1
	for _, key := range target.Keys {
		m := findMember(obj, key)
		if m == nil {
			if m, err = addMember(obj, key, map[string]any{}, style, depth); err != nil {
				return nil, err
			}
		}
		child, isObject := m.Value.Value.(*hujson.Object)
		if !isObject {
			if lit, isLiteral := m.Value.Value.(hujson.Literal); !isLiteral || string(lit) != "null" {
				return nil, fmt.Errorf("%q is not an object (fix or move the file, then retry)", key)
			}
			child = &hujson.Object{}
			m.Value.Value = child
		}
		obj = child
		depth++
	}
	if target.NestedKey != "" {
		if m := findMember(obj, target.NestedKey); m != nil {
			if child, isObject := m.Value.Value.(*hujson.Object); isObject && !looksLikeServer(child) {
				obj = child
				depth++
			}
		}
	}
	if m := findMember(obj, name); m != nil {
		if sameServer(decoded(m.Value), serverURL) {
			return nil, nil
		}
		return nil, errDifferent(name)
	}
	if _, err := addMember(obj, name, entryFor(target, serverURL), style, depth); err != nil {
		return nil, err
	}
	out := root.Pack()
	if !bytes.HasSuffix(out, []byte("\n")) {
		out = append(out, '\n')
	}
	if check, err := hujson.Standardize(bytes.Clone(out)); err != nil || !json.Valid(check) {
		return nil, errors.New("the server could not be added without breaking the file; add it by hand (nothing was written)")
	}
	return out, nil
}

func decoded(v hujson.Value) any {
	std := v.Clone()
	std.Standardize()
	var out any
	if err := json.Unmarshal(std.Pack(), &out); err != nil {
		return nil
	}
	return out
}

func looksLikeServer(obj *hujson.Object) bool {
	for _, key := range serverShapeKeys {
		if findMember(obj, key) != nil {
			return true
		}
	}
	return false
}

type jsonStyle struct {
	pretty bool
	unit   string
	eol    string
}

func styleOf(root *hujson.Object) jsonStyle {
	if len(root.Members) == 0 {
		return jsonStyle{pretty: true, unit: "  ", eol: "\n"}
	}
	before := string(root.Members[0].Name.BeforeExtra)
	i := strings.LastIndexByte(before, '\n')
	if i < 0 {
		return jsonStyle{}
	}
	eol := "\n"
	if strings.Contains(before, "\r\n") {
		eol = "\r\n"
	}
	unit := before[i+1:]
	if unit == "" || strings.Trim(unit, " \t") != "" {
		unit = "  "
	}
	return jsonStyle{pretty: true, unit: unit, eol: eol}
}

func findMember(obj *hujson.Object, key string) *hujson.ObjectMember {
	for i := len(obj.Members) - 1; i >= 0; i-- {
		if lit, ok := obj.Members[i].Name.Value.(hujson.Literal); ok && lit.String() == key {
			return &obj.Members[i]
		}
	}
	return nil
}

func addMember(obj *hujson.Object, key string, value any, style jsonStyle, depth int) (*hujson.ObjectMember, error) {
	member := hujson.ObjectMember{Name: hujson.Value{Value: hujson.String(key)}}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if style.pretty {
		indent := strings.Repeat(style.unit, depth)
		if encoded, err = json.MarshalIndent(value, indent, style.unit); err != nil {
			return nil, err
		}
		encoded = bytes.ReplaceAll(encoded, []byte("\n"), []byte(style.eol))
		member.Name.BeforeExtra = hujson.Extra(style.eol + indent)
		member.Value.BeforeExtra = hujson.Extra(" ")
		if comment := bytes.TrimRight(obj.AfterExtra, " \t\r\n"); len(comment) > 0 {
			member.Name.BeforeExtra = append(append(hujson.Extra{}, comment...), member.Name.BeforeExtra...)
		}
		obj.AfterExtra = hujson.Extra(style.eol + strings.Repeat(style.unit, depth-1))
	}
	parsed, err := hujson.Parse(encoded)
	if err != nil {
		return nil, err
	}
	member.Value.Value = parsed.Value
	obj.Members = append(obj.Members, member)
	return &obj.Members[len(obj.Members)-1], nil
}

func tomlServer(data []byte, name string) (any, bool, error) {
	var root map[string]any
	if len(bytes.TrimSpace(data)) > 0 {
		if err := toml.Unmarshal(data, &root); err != nil {
			return nil, false, err
		}
	}
	rawServers, exists := root[tomlTable]
	if !exists {
		return nil, false, nil
	}
	servers, ok := rawServers.(map[string]any)
	if !ok {
		return nil, false, fmt.Errorf("%q is not a table", tomlTable)
	}
	existing, found := servers[name]
	return existing, found, nil
}

func planTOML(raw []byte, target *agents.MCPInstallTarget, name, serverURL string) ([]byte, error) {
	existing, found, err := tomlServer(raw, name)
	if err != nil {
		return nil, fmt.Errorf("not valid TOML: %w (fix or move the file, then retry)", err)
	}
	if found {
		if sameServer(existing, serverURL) {
			return nil, nil
		}
		return nil, errDifferent(name)
	}
	eol := "\n"
	if bytes.Contains(raw, []byte("\r\n")) {
		eol = "\r\n"
	}
	var b bytes.Buffer
	b.Write(raw)
	if len(raw) > 0 {
		if !bytes.HasSuffix(raw, []byte("\n")) {
			b.WriteString(eol)
		}
		b.WriteString(eol)
	}
	b.WriteString("[" + tomlTable + "." + name + "]" + eol)
	b.WriteString(target.URLField + " = " + string(hujson.String(serverURL)) + eol)
	out := b.Bytes()
	if written, ok, err := tomlServer(out, name); err != nil || !ok || !sameServer(written, serverURL) {
		return nil, errors.New("the server could not be added without breaking the file; add it by hand (nothing was written)")
	}
	return out, nil
}
