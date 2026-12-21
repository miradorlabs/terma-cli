package coach

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestTermaLineVectorsMatchPlatform(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "terma_line_vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vectors []struct {
		Name  string
		Input string
		Want  []termaLine
	}
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors) == 0 {
		t.Fatal("no vectors")
	}
	for _, v := range vectors {
		t.Run(v.Name, func(t *testing.T) {
			got, block := scanTermaLines(v.Input)
			if len(got) == 0 && len(v.Want) == 0 {
				if block != "" {
					t.Fatalf("block = %q, want none", block)
				}
				return
			}
			if !reflect.DeepEqual(got, v.Want) {
				t.Fatalf("got %+v, want %+v", got, v.Want)
			}
		})
	}
}
