package relayexport

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strconv"

	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

// configLine is the only line of a plugin that differs per machine: JSON, or a string of it.
var configLine = regexp.MustCompile(`(?m)^(?:const CONFIG(?:: TermaConfig \| null)? = (\{.*\})(?: /\* terma:config \*/)?|CONFIG_JSON = (".*")  # terma:config)$`)

// templates are the SHA-256 of every plugin 0.3.0 to 0.3.3 write, without its configLine.
var templates = []string{
	"399ccc63a015a2388e7c40fce38bc5a2fb70e5a27289c6c1ee9f446718403faf", // DeepSeek Harness
	"0e926f34ef7afeb1c5cad9f6a525bd670c07f8f6f5b64bf3cc1aee5b2ce67922", // Hermes
	"22a8dd8432499f8190fba89e8e6c7c1d45448251a8ccafdd4b8fcb5925c0644a", // OpenCode
	"e2fc37d78f212ca3dbd31b96ab9a5b689e773964fac672dda5eece07d6d8d915", // Pi
	"a3e6c16ea40aa83fe0b96c43f21dce08707304c9eee51b2241bc0db3671b09dc", // OMP
	"2c4abaedd5905189469bb7cdf09dc914250d72139d0c107fd83a33077bd7eb8c", // Pi and OMP, 0.3.0 and 0.3.1
	"3611de4c9611020a8ebb641ad72a28af18ae9a7638173f2692f583dccf3b6c44", // OMP's hooks, 0.3.0 and 0.3.1
}

// Generated reports whether data is a plugin as 0.3.x wrote it, whatever its configuration.
func Generated(data []byte) bool {
	at := configLine.FindSubmatchIndex(data)
	if at == nil {
		return false
	}
	var cfg []byte
	if at[2] >= 0 {
		cfg = data[at[2]:at[3]]
	} else {
		text, err := strconv.Unquote(string(data[at[4]:at[5]]))
		if err != nil {
			return false
		}
		cfg = []byte(text)
	}
	sum := sha256.Sum256(slices.Concat(data[:at[0]], data[at[1]:]))
	return json.Valid(cfg) && slices.Contains(templates, hex.EncodeToString(sum[:]))
}

// LeaveChanged is the note for the plugin at path, when there is one that is not as terma wrote
// it; empty otherwise. byHand undoes it.
func LeaveChanged(path, byHand string) (string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) || err == nil && Generated(data) {
		return "", nil
	}
	return "Left " + output.TildePath(path) + " as it is: it is not as terma wrote it, so it can hold work of yours. If it still sends to the relay, which is gone, " + byHand + ".", err
}
