package omp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func ompOnPath(t *testing.T, version string) {
	t.Helper()
	bin := t.TempDir()
	write(t, filepath.Join(bin, "omp"), "#!/bin/sh\necho omp/"+version+"\n", 0o700)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestOMPBefore18_18_2IsRefused(t *testing.T) {
	for _, c := range []struct {
		version string
		refused bool
	}{
		{"18.0.0", true}, {"18.9.4-beta.1", true}, {"18.17.0", true}, {"18.18.1", true},
		{"18.18.2", false}, {"18.22.2", false}, {"19.0.0", false}, {"19.0.0-beta.2+build.7", false}, {"19.1.1", false}, {"20.0.1", false},
		{"nightly", false},
	} {
		t.Run(c.version, func(t *testing.T) {
			a, env := ompIn(t)
			ompOnPath(t, c.version)
			if installed := a.Installed(context.Background()); installed == c.refused {
				t.Errorf("installed %v for OMP %s", installed, c.version)
			}
			_, err := a.ConfigureRelay(context.Background(), relayConfig())
			if refused := err != nil; refused != c.refused {
				t.Fatalf("setup error %v, want refused %v", err, c.refused)
			}
			if !c.refused {
				detail, _, problem := a.RelayProblem("127.0.0.1:43180")
				if problem {
					t.Errorf("doctor reports a problem: %s", detail)
				}
				return
			}
			if !strings.Contains(err.Error(), "OMP 18.18.2 or later is required") || !strings.Contains(err.Error(), c.version) {
				t.Errorf("setup said %q", err)
			}
			if _, statErr := os.Stat(env); !os.IsNotExist(statErr) {
				t.Errorf("setup wrote the .env of an OMP it refused")
			}
			if dir, _ := ompAgentDir(); dir != "" {
				if _, statErr := os.Stat(filepath.Join(dir, extensionPath)); !os.IsNotExist(statErr) {
					t.Errorf("setup wrote the extension of an OMP it refused")
				}
			}
			detail, fix, problem := a.RelayProblem("127.0.0.1:43180")
			if !problem || !strings.Contains(detail, "OMP 18.18.2 or later is required") || fix == "" {
				t.Errorf("doctor: problem %v %q %q", problem, detail, fix)
			}
		})
	}
}
