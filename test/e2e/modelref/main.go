package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"
)

func main() {
	out := flag.String("out", "docs/models", "the published tree to merge into")
	harnesses := flag.String("harnesses", "", "where the Harness Reference is published (a URL, …/docs/harnesses, or a folder), for which harnesses use each model; only builds not yet read are fetched")
	probeMode := flag.String("probe", "new", "which models to probe where a vendor's key is set: new (never probed), all, none, or daily (new, and each model a day after its probes last answered, kept in probes.json)")
	only := flag.String("vendors", "", "read only these vendors (comma-separated ids); the others keep what was published")
	site := flag.String("site", "https://terma.ai", "the reference's public site, for the links announcements carry")
	announcePath := flag.String("announce", "", "write newly verified model releases to this JSON file")
	since := flag.String("announce-since", "", "also announce a model released on or after this date (YYYY-MM-DD) when its vendor is published for the first time")
	nowFlag := flag.String("now", "", "the time the run takes for its own, RFC 3339 (default the current time)")
	watchFor := flag.Duration("watch", 0, "only watch for new models this long: read each source over and over, and post a model to Slack ($"+envSlackWebhook+") the first time any of them names it")
	watchEvery := flag.Duration("every", time.Minute, "how often -watch reads a source (a catalog: every 10 minutes at most)")
	watchDry := flag.Bool("dry-run", false, "log what -watch would post, and remember nothing")
	watchPath := flag.String("state", "new-models.json", "the models -watch knows, and where it saw each first")
	flag.Parse()

	if *watchFor > 0 {
		if err := watch(newClient(), *watchPath, *watchFor, *watchEvery, *watchDry); err != nil {
			fail(err)
		}
		return
	}
	now := time.Now().UTC()
	if *nowFlag != "" {
		at, err := time.Parse(time.RFC3339, *nowFlag)
		if err != nil {
			fail(fmt.Errorf("-now: %w", err))
		}
		now = at.UTC()
	}
	switch *probeMode {
	case "new", "all", "none", "daily":
	default:
		fail(fmt.Errorf("-probe %q: want new, all, none or daily", *probeMode))
	}
	ctx := context.Background()
	c := newClient()
	prev, err := readPublished(*out)
	if err != nil {
		fail(err)
	}
	wanted := map[string]bool{}
	for v := range strings.SplitSeq(*only, ",") {
		if v = strings.TrimSpace(v); v != "" {
			if vendorByID(v) == nil {
				fail(fmt.Errorf("-vendors: no vendor %q", v))
			}
			wanted[v] = true
		}
	}
	r := read(ctx, c, wanted, now)
	var builds harnessBuilds
	if err := readOptional(filepath.Join(*out, harnessBuildsFile), &builds); err != nil {
		fail(err)
	}
	if *harnesses != "" {
		updated, errs := readHarnessBuilds(ctx, harnessesAt(c, *harnesses), &builds)
		for _, err := range errs {
			r.failed["harnesses"] = err.Error()
		}
		builds = *updated
		if err := writeJSON(filepath.Join(*out, harnessBuildsFile), builds); err != nil {
			fail(err)
		}
	}
	uses := harnessUses(&builds)
	changelogs := map[string][]ChangelogEntry{}
	for _, v := range vendors {
		if len(wanted) > 0 && !wanted[v.id] || v.changelogMD == "" {
			continue
		}
		entries, err := changelogEntries(ctx, c, v, now)
		if err != nil {
			r.failed[v.id+"-changelog"] = err.Error()
			continue
		}
		changelogs[v.id] = entries
	}
	var state probeState
	if err := readOptional(filepath.Join(*out, probeStateFile), &state); err != nil {
		fail(err)
	}
	mode := *probeMode
	var probe func(*Snapshot) *Probes
	if mode != "none" {
		probe = func(s *Snapshot) *Probes {
			v := vendorByID(s.Vendor)
			if v == nil || v.probe == nil || v.keyEnv == "" {
				return nil
			}
			key := os.Getenv(v.keyEnv)
			if key == "" || (len(wanted) > 0 && !wanted[v.id]) {
				return nil
			}
			if !needsProbe(s, mode, state.Models[s.ID], now) {
				return nil
			}
			return v.probe(ctx, c, key, s)
		}
	}
	res, err := publish(*out, r, prev, uses, changelogs, probe)
	if err != nil {
		fail(err)
	}
	next := probeState{SchemaVersion: schemaVersion, Models: map[string]time.Time{}, Pending: state.Pending}
	for id, at := range state.Models {
		if res.snaps[id] != nil {
			next.Models[id] = at
		}
	}
	for _, id := range res.observed {
		next.Models[id] = now
	}
	report(r, res)
	if *announcePath != "" {
		if err := writeJSON(*announcePath, announcements(res, strings.TrimSuffix(*site, "/"), *since, &next)); err != nil {
			fail(err)
		}
	}
	if err := writeJSON(filepath.Join(*out, probeStateFile), next); err != nil {
		fail(err)
	}
}

func read(ctx context.Context, c *client, wanted map[string]bool, now time.Time) *run {
	r := &run{now: now, read: map[string]bool{}, failed: map[string]string{}, wanted: wanted, keyed: map[string]bool{}}
	for _, v := range vendors {
		r.keyed[v.id] = v.keyEnv != "" && os.Getenv(v.keyEnv) != ""
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	got := func(source string, obs []observation, err error) {
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			r.failed[source] = err.Error()
			return
		}
		r.read[source] = true
		for _, o := range obs {
			if len(wanted) == 0 || wanted[o.vendor] {
				r.obs = append(r.obs, o)
			}
		}
	}
	for _, v := range vendors {
		if len(wanted) > 0 && !wanted[v.id] {
			continue
		}
		if v.docs != nil {
			wg.Go(func() {
				obs, err := v.docs(ctx, c, now)
				got(v.id+"-docs", obs, err)
			})
		}
		if v.api != nil && v.keyEnv != "" {
			if key := os.Getenv(v.keyEnv); key != "" {
				wg.Go(func() {
					obs, err := v.api(ctx, c, key)
					got(v.id+"-api", obs, err)
				})
			}
		}
	}
	for _, cat := range catalogs {
		wg.Go(func() {
			obs, err := cat.read(ctx, c)
			got(cat.name, obs, err)
			if err != nil {
				return
			}
			seen := map[string]bool{}
			for _, o := range obs {
				seen[o.vendor] = true
			}
			mu.Lock()
			for _, v := range vendors {
				if v.catalogLists && v.inCatalog(cat.name) && (len(wanted) == 0 || wanted[v.id]) && !seen[v.id] {
					r.failed[cat.name+"/"+v.id] = "no models parsed"
				}
			}
			mu.Unlock()
		})
	}
	wg.Wait()
	sort.SliceStable(r.obs, func(i, j int) bool { return r.obs[i].source < r.obs[j].source })
	return r
}

func report(r *run, res *result) {
	var read []string
	for src := range r.read {
		read = append(read, src)
	}
	sort.Strings(read)
	fmt.Fprintf(os.Stderr, "modelref: read %s\n", strings.Join(read, ", "))
	for src, err := range r.failed {
		fmt.Fprintf(os.Stderr, "modelref: not read %s: %s\n", src, err)
	}
	fmt.Fprintf(os.Stderr, "modelref: %d models, %d new\n", len(res.snaps), len(res.new))
}

const probeStateFile = "probes.json"

type probeState struct {
	SchemaVersion int                  `json:"schema_version"`
	Models        map[string]time.Time `json:"models"`
	Pending       []string             `json:"pending_announcements,omitempty"`
}

func needsProbe(s *Snapshot, mode string, last, now time.Time) bool {
	switch mode {
	case "all":
		return true
	case "new", "daily":
		p := (*Probes)(nil)
		if s.API != nil {
			p = s.API.Probes
		}
		if p == nil || len(p.Params) == 0 && p.Unavailable == "" {
			return true
		}
		return mode == "daily" && (last.IsZero() || now.Sub(last) >= 24*time.Hour)
	}
	return false
}

func reflectEqual(a, b any) bool { return reflect.DeepEqual(roundTrip(a), roundTrip(b)) }

func fail(err error) {
	fmt.Fprintln(os.Stderr, "modelref:", err)
	os.Exit(1)
}
