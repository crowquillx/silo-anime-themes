package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crowquillx/silo-anime-themes/internal/mapping"
	"github.com/crowquillx/silo-theme-songs/pkg/pluginapp"
	"github.com/crowquillx/silo-theme-songs/pkg/provider"
	"github.com/crowquillx/silo-theme-songs/pkg/siloapi"
	"github.com/hashicorp/go-hclog"
)

func skipRefresh(a *Adapter) {
	for _, name := range []string{"anibridge-v3.json", "anime-lists.xml"} {
		a.nextRefresh[name] = time.Now().Add(time.Hour)
	}
}

func TestAdapterCachedMappingAndSeasonSelection(t *testing.T) {
	dir := t.TempDir()
	mapping := []byte(`{"$meta":{"schema_version":"3.0.3"},"tvdb_show:262954:s2":{"anidb:10206:R":{"1-24":"1-24"},"anidb:10835:R":{"25-48":"1-24"}}}`)
	if e := os.WriteFile(filepath.Join(dir, "anibridge-v3.json"), mapping, 0600); e != nil {
		t.Fatal(e)
	}
	cfg, _ := json.Marshal(ProviderConfig{SelectionOverrides: map[string][]string{"show:s2": {"animethemes-5-7"}}})
	p, e := New(pluginapp.Config{StateDir: dir, FFprobe: "ffprobe", Provider: cfg})
	if e != nil {
		t.Fatal(e)
	}
	a := p.(*Adapter)
	skipRefresh(a)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("filter[resource][external_id]")
		if id != "10206,10835" {
			t.Errorf("unexpected AniDB filter %q", id)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"anime":[{"id":1,"resources":[{"site":"AniDB","external_id":10206}],"animethemes":[{"id":5,"type":"OP","sequence":1,"slug":"op-one","animethemeentries":[{"id":6,"videos":[{"id":7,"overlap":"None","audio":{"id":7,"link":"https://a.animethemes.moe/op.ogg","filename":"op.ogg","size":100}}]}]}]},{"id":2,"resources":[{"site":"AniDB","external_id":10835}],"animethemes":[{"id":8,"type":"ED","sequence":1,"slug":"ed-one","animethemeentries":[{"id":9,"videos":[{"id":10,"overlap":"None","audio":{"id":11,"link":"https://a.animethemes.moe/ed.ogg","filename":"ed.ogg","size":100}}]}]}]}],"links":{"next":null}}`))
	}))
	defer srv.Close()
	a.themes.BaseURL = srv.URL
	a.themes.HTTP = srv.Client()
	target := pluginapp.Target{Item: siloapi.Item{ID: "show", TVDB: "262954", Type: "series"}, Season: &siloapi.Season{Number: 2}, Episodes: []int{1}}
	got, e := a.Select(context.Background(), target)
	if e != nil {
		t.Fatal(e)
	}
	if len(got) != 1 || got[0].ID != "animethemes-5-7" || got[0].Extension != "ogg" || got[0].Extract {
		t.Fatalf("wrong candidates: %+v", got)
	}
	delete(a.config.SelectionOverrides, "show:s2")
	got, e = a.Select(context.Background(), target)
	if e != nil || len(got) != 2 || got[0].ID != "animethemes-8-11" || got[1].ID != "animethemes-5-7" {
		t.Fatalf("partial media pruned a mapped cour: %+v %v", got, e)
	}
	a.config.SelectionOverrides["show:s2"] = []string{"animethemes-5-999"}
	if _, e := a.Select(context.Background(), target); e == nil {
		t.Fatal("unavailable override was silently ignored")
	}
}

func TestPreflightReportsMissingFFprobe(t *testing.T) {
	p, e := New(pluginapp.Config{StateDir: t.TempDir(), FFprobe: "/nonexistent/ffprobe"})
	if e != nil {
		t.Fatal(e)
	}
	if e = p.(*Adapter).Preflight(context.Background(), pluginapp.Candidate{URL: "https://a.animethemes.moe/test.ogg", Extension: "ogg"}); !provider.IsCode(e, provider.MissingTool) {
		t.Fatalf("expected missing tool, got %v", e)
	}
	if e = p.(*Adapter).Preflight(context.Background(), pluginapp.Candidate{URL: "https://unlisted.example/test.ogg", Extension: "ogg"}); !provider.IsCode(e, provider.UnsafeURL) {
		t.Fatalf("expected unsafe URL, got %v", e)
	}
}

func TestCrossProviderScopeDisagreementIsAmbiguous(t *testing.T) {
	dir := t.TempDir()
	data := []byte(`{"$meta":{"schema_version":"3"},"tvdb_show:10:s1":{"anidb:20:R":{"1-12":"1-12"}},"tmdb_show:30:s1":{"anidb:20:S":{"1-12":"1-12"}}}`)
	if err := os.WriteFile(filepath.Join(dir, "anibridge-v3.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	p, err := New(pluginapp.Config{StateDir: dir, FFprobe: "ffprobe"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.(*Adapter).resolve(pluginapp.Target{Item: siloapi.Item{ID: "show", Type: "series", TVDB: "10", TMDB: "30"}, Season: &siloapi.Season{Number: 1}})
	if err != nil || got.Status != "ambiguous" {
		t.Fatalf("regular/special disagreement accepted: %+v %v", got, err)
	}
}

func TestInvalidManualMappingIsReported(t *testing.T) {
	cfg, _ := json.Marshal(ProviderConfig{ManualMappings: map[string][]string{"tvdb_show:10:s1": {"20", "anidb:21"}, "tvdb_show:10:s2": {}}})
	p, err := New(pluginapp.Config{StateDir: t.TempDir(), FFprobe: "ffprobe", Provider: cfg})
	if err != nil {
		t.Fatal(err)
	}
	a := p.(*Adapter)
	skipRefresh(a)
	target := pluginapp.Target{Item: siloapi.Item{ID: "show", Type: "series", TVDB: "10"}, Season: &siloapi.Season{Number: 1}}
	if _, err = a.Select(context.Background(), target); err == nil || !strings.Contains(err.Error(), "anidb:21") {
		t.Fatalf("invalid manual mapping was hidden: %v", err)
	}
	target.Season.Number = 2
	if got, err := a.Select(context.Background(), target); err != nil || len(got) != 0 {
		t.Fatalf("disabled mapping: %+v %v", got, err)
	}
}

func TestFailedMappingSourceIsLoggedAndRetried(t *testing.T) {
	calls := map[string]int{}
	down := true
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls[r.URL.Path]++
		switch {
		case r.URL.Path == "/lists":
			w.Write([]byte(`<anime-list><anime anidbid="1" tvdbid="10" defaulttvdbseason="1"/></anime-list>`))
		case down:
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.Write([]byte(`{"$meta":{"schema_version":"3"},"tvdb_show:10:s1":{"anidb:2:R":{"1-12":"1-12"}}}`))
		}
	}))
	defer srv.Close()
	var logs bytes.Buffer
	cfg, _ := json.Marshal(ProviderConfig{AniBridgeURL: srv.URL + "/bridge", AnimeListsURL: srv.URL + "/lists"})
	p, err := New(pluginapp.Config{StateDir: t.TempDir(), FFprobe: "ffprobe", Provider: cfg, Log: hclog.New(&hclog.LoggerOptions{Output: &logs})})
	if err != nil {
		t.Fatal(err)
	}
	a := p.(*Adapter)
	a.mapping.HTTP = srv.Client()
	for range 2 {
		if err = a.refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if calls["/bridge"] != 1 || calls["/lists"] != 1 {
		t.Fatalf("refresh did not wait: %v", calls)
	}
	if !strings.Contains(logs.String(), "anibridge-v3.json") || !strings.Contains(logs.String(), "HTTP 500") {
		t.Fatalf("failed source was not logged: %q", logs.String())
	}
	if wait := time.Until(a.nextRefresh["anibridge-v3.json"]); wait > refreshRetry {
		t.Fatalf("failed source waits %s", wait)
	}
	down = false
	a.nextRefresh["anibridge-v3.json"] = time.Now()
	if err = a.refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := a.mapping.Resolver().Resolve(mapping.Query{Provider: "tvdb_show", ID: "10", Season: 1})
	if calls["/bridge"] != 2 || calls["/lists"] != 1 || got.Matches[0].AniDBID != "2" {
		t.Fatalf("retry: %v %+v", calls, got)
	}
}

func TestMappingFailureHidesURLAndKeepsOrder(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	client := srv.Client()
	srv.Close()
	cfg, _ := json.Marshal(ProviderConfig{AniBridgeURL: srv.URL + "/bridge?token=secret", AnimeListsURL: srv.URL + "/lists?token=secret"})
	p, err := New(pluginapp.Config{StateDir: t.TempDir(), FFprobe: "ffprobe", Provider: cfg})
	if err != nil {
		t.Fatal(err)
	}
	a := p.(*Adapter)
	a.mapping.HTTP = client
	err = a.refresh(context.Background())
	if err == nil || strings.Contains(err.Error(), "secret") || !strings.HasPrefix(err.Error(), "anibridge-v3.json: ") || !strings.Contains(err.Error(), "\nanime-lists.xml: ") {
		t.Fatalf("mapping failure: %v", err)
	}
}

func TestCancelledMappingUpdateIsNotAFailedSource(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "anibridge-v3.json"), []byte(`{"$meta":{"schema_version":"3"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := New(pluginapp.Config{StateDir: dir, FFprobe: "ffprobe"})
	if err != nil {
		t.Fatal(err)
	}
	a := p.(*Adapter)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err = a.refresh(ctx); err != context.Canceled || len(a.nextRefresh) != 0 {
		t.Fatalf("cancelled refresh: %v %v", err, a.nextRefresh)
	}
}
