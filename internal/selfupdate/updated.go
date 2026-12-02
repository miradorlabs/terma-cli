package selfupdate

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const updatedFile = "updated.json"

type Updated struct {
	At      time.Time `json:"at"`
	From    string    `json:"from"`
	To      string    `json:"to"`
	Through string    `json:"through,omitempty"`
	Method  string    `json:"method,omitempty"`
	Told    bool      `json:"told,omitempty"`
}

func LoadUpdated(dir string) (Updated, bool) {
	var u Updated
	data, err := os.ReadFile(statePath(dir, updatedFile))
	if err != nil || json.Unmarshal(data, &u) != nil || u.To == "" {
		return Updated{}, false
	}
	return u, true
}

func saveUpdated(dir string, u Updated) {
	_ = config.WriteJSON(statePath(dir, updatedFile), u, 0o600)
}

func (u Updated) How() string {
	switch {
	case u.Through != "":
		return u.Through
	case u.Method == semconv.TermaInstallMethodNpm:
		return "npm package, in place"
	}
	return "in place"
}

func TellUpdated(dir string) string {
	unlock, err := Lock(dir)
	if err != nil {
		return ""
	}
	defer unlock()
	u, ok := LoadUpdated(dir)
	if !ok || u.Told {
		return ""
	}
	u.Told = true
	saveUpdated(dir, u)
	return fmt.Sprintf("terma updated itself in the background: %s → %s (%s).", u.From, u.To, u.How())
}
