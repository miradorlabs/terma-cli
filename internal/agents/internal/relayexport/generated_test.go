package relayexport

import (
	"strings"
	"testing"
)

// A plugin is terma's only with a whole configuration in a template a release wrote.
func TestGeneratedNeedsATemplateAndAConfiguration(t *testing.T) {
	t.Parallel()
	for _, data := range []string{
		"", "// Terma extension for Pi\n",
		"const CONFIG = {\"version\":1}\n",
		"// Terma plugin\nconst CONFIG: TermaConfig | null = {\"version\":1} /* terma:config */\n",
		strings.Repeat("CONFIG_JSON = \"{}\"  # terma:config\n", 2),
	} {
		if Generated([]byte(data)) {
			t.Errorf("Generated(%q)", data)
		}
	}
}
