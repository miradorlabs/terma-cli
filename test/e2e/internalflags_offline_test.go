package e2e

import (
	"slices"
	"testing"

	"github.com/miradorlabs/terma-cli/e2e/refdiff"
)

func TestInternalFlagsInOffline(t *testing.T) {
	names, stems := InternalFlagsIn([]byte("xtengu_modular_emersontengu_staged_suttontengu_stateless_swanmade_up_message"+
		"tengu_ccr_init_park_reporttengu_calm_turtlemodel\x00tengu_exittengu_quiet_lark"), "tengu_")
	if want := []string{"tengu_modular_emerson", "tengu_staged_sutton"}; !slices.Equal(names, want) {
		t.Errorf("names %v, want %v", names, want)
	}
	if want := "calm_tur ccr_ini modular_eme quiet_lar staged_sut stateless_swa"; stems != want {
		t.Errorf("stems %q, want %q", stems, want)
	}
	if names, stems := InternalFlagsIn([]byte("tengu_staged_suttontengu_"), internalFlagPrefixes["codex"]); names != nil || stems != "" {
		t.Errorf("a harness without a prefix read %v, %q", names, stems)
	}
}

func TestInternalFlagsSurviveShuffledStrings(t *testing.T) {
	facts := func(data string) map[string]any {
		names, stems := InternalFlagsIn([]byte(data), "tengu_")
		list := []any{}
		for _, n := range names {
			list = append(list, n)
		}
		return map[string]any{"internal_flags": list, "internal_flag_stems": stems}
	}
	a := &refdiff.Snapshot{Platform: "darwin/arm64", Binary: facts("tengu_calm_turtlemodel tengu_brass_meadowtengu_kind_orbittengu_x")}
	b := &refdiff.Snapshot{Platform: "darwin/arm64", Binary: facts("tengu_calm_turtletengu_kind_orbitwhile tengu_staged_suttontengu_x")}
	step := refdiff.BuildOf(a, b).InternalFlags
	if !slices.Equal(step.Added, []string{"tengu_staged_sutton"}) || !slices.Equal(step.Removed, []string{"tengu_brass_meadow"}) {
		t.Errorf("step = %+v", step)
	}
}
