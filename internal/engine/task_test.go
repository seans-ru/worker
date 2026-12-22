package engine

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Geardung/seans-worker/internal/backend"
	"github.com/Geardung/seans-worker/internal/config"
	"github.com/Geardung/seans-worker/internal/media"
	"github.com/Geardung/seans-worker/internal/qbit"
	"github.com/Geardung/seans-worker/internal/stream"
	"github.com/Geardung/seans-worker/internal/transcode"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
}

func TestIsActiveState(t *testing.T) {
	tests := []struct {
		state string
		want  bool
	}{
		{"downloading", true},
		{"forcedDL", true},
		{"stalledDL", true},
		{"checkingDL", true},
		{"queuedDL", true},
		{"metaDL", true},
		{"stoppedUP", false},
		{"pausedUP", false},
		{"uploading", false},
		{"stalledUP", false},
		{"unknown", false},
	}

	for _, tt := range tests {
		if got := isActiveState(tt.state); got != tt.want {
			t.Errorf("isActiveState(%q) = %v, want %v", tt.state, got, tt.want)
		}
	}
}

func TestRelativePath(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"/Show/S01/E01.mkv", "Show/S01/E01.mkv"},
		{"Show/S01/E01.mkv", "Show/S01/E01.mkv"},
		{"", ""},
	}
	for _, tt := range tests {
		if got := relativePath(tt.input); got != tt.want {
			t.Errorf("relativePath(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestTaskError(t *testing.T) {
	err := &TaskError{Reason: "stalled", Permanent: true}
	if err.Error() != "stalled" {
		t.Errorf("expected stalled, got %s", err.Error())
	}
}

func TestConfigLoad_Defaults(t *testing.T) {
	t.Setenv("BACKEND_URL", "http://localhost:9999")
	t.Setenv("WORKER_REG_SECRET", "test-secret")
	t.Setenv("QBIT_API_KEY", "qbt_testkey123")
	t.Setenv("S3_ACCESS_KEY", "AKIAKEY")
	t.Setenv("S3_SECRET_KEY", "secret")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.BackendURL != "http://localhost:9999" {
		t.Errorf("expected backend URL, got %s", cfg.BackendURL)
	}
	if cfg.RegSecret != "test-secret" {
		t.Errorf("expected reg secret, got %s", cfg.RegSecret)
	}
	if cfg.ClaimInterval != 10*time.Second {
		t.Errorf("expected 10s claim interval, got %v", cfg.ClaimInterval)
	}
	if cfg.HeartbeatInterval != 60*time.Second {
		t.Errorf("expected 60s heartbeat, got %v", cfg.HeartbeatInterval)
	}
	if cfg.MaxConcurrentTasks != 1 {
		t.Errorf("expected 1 max tasks, got %d", cfg.MaxConcurrentTasks)
	}
}

func TestConfigLoad_MissingRequired(t *testing.T) {
	t.Setenv("BACKEND_URL", "")
	t.Setenv("WORKER_REG_SECRET", "")
	t.Setenv("QBIT_API_KEY", "")

	_, err := config.Load()
	if err == nil {
		t.Fatal("expected error for missing required config")
	}
}

func TestDescribeGroupsIncludesExtendedAssets(t *testing.T) {
	paths := []string{
		"Anime/[SubsPlease] Frieren - 01 [1080p].mkv",
		"Anime/[SubsPlease] Frieren - 01 [AniLibria] [1080p].mkv",
		"Anime/Voices/AniLibria/01.flac",
		"Anime/Subs/Rus [Full]/01.ass",
		"Anime/Fonts/Noto.ttf",
		"Anime/poster.jpg",
	}
	sizes := []int64{1000, 950, 100, 10, 5, 20}
	cat := media.Classify(paths, sizes, nil)
	groups := describeGroups(cat)
	if len(groups) != 1 {
		t.Fatalf("groups=%d want 1", len(groups))
	}
	g := groups[0]
	if alts, ok := g["alt_videos"].([]map[string]any); !ok || len(alts) != 1 {
		t.Errorf("alt_videos=%v want len 1", g["alt_videos"])
	}
	if arts, ok := g["artwork"].([]map[string]any); !ok || len(arts) != 1 {
		t.Errorf("artwork=%v want len 1", g["artwork"])
	}
	if fonts, ok := g["fonts"].([]string); !ok || len(fonts) != 1 {
		t.Errorf("fonts=%v want len 1", g["fonts"])
	}
}

func TestBuildEpisodeLayoutsAndReadyCheck(t *testing.T) {
	tmp := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmp, "t1", "Show"), 0o755); err != nil {
		t.Fatal(err)
	}
	ep1Path := filepath.Join(tmp, "t1", "Show", "ep01.mkv")
	ep2Path := filepath.Join(tmp, "t1", "Show", "ep02.mkv")
	_ = os.WriteFile(ep1Path, make([]byte, 64), 0o644)
	_ = os.WriteFile(ep2Path, make([]byte, 64), 0o644)

	files := []qbit.TorrentFile{
		{Index: 0, Name: "Show/ep01.mkv", Size: 64},
		{Index: 1, Name: "Show/ep02.mkv", Size: 64},
	}
	paths := []string{files[0].Name, files[1].Name}
	sizes := []int64{files[0].Size, files[1].Size}
	cat := media.Classify(paths, sizes, nil)
	ranked := cat.RankedGroups()
	if len(ranked) != 2 {
		t.Fatalf("ranked=%d want 2", len(ranked))
	}

	allLayouts := fileLayoutsFromQBit(files, 32)
	epLayouts := buildEpisodeLayouts(ranked, allLayouts)

	tr := &taskRunner{
		cfg:        &config.Config{StagingDir: tmp, StreamSegmentSize: 32},
		task:       &backend.Task{TaskID: "t1"},
		state:      &TaskState{},
		logger:     testLogger(),
		groups:     ranked,
		epLayouts:  epLayouts,
		epEnqueued: map[int]bool{},
		epReadyCh:  make(chan int, 2),
	}

	// Only ep01 pieces (pieces 0 and 1) are downloaded; ep02 (pieces 2 and 3) is still downloading.
	states := []stream.PieceState{
		stream.PieceDownloaded, stream.PieceDownloaded,
		stream.PieceMissing, stream.PieceMissing,
	}
	tr.enqueueReadyEpisodes(states)

	select {
	case idx := <-tr.epReadyCh:
		if idx != 0 {
			t.Errorf("expected ep 0 enqueued, got %d", idx)
		}
	default:
		t.Fatalf("expected ep 0 to be enqueued (epLayouts=%+v, states=%+v)", epLayouts, states)
	}
	select {
	case idx := <-tr.epReadyCh:
		t.Errorf("ep %d should not be enqueued yet", idx)
	default:
	}
}

func TestProcessEpisodeHLS_AllRankedGroupsOrder(t *testing.T) {
	var initOrder []int
	var completeCount int
	var eventLog []string

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/worker/register", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"worker_token":"tok-1"}`))
	})
	mux.HandleFunc("POST /api/worker/hls/init", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			TaskID  string `json:"task_id"`
			Season  int    `json:"season"`
			Episode int    `json:"episode"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		initOrder = append(initOrder, body.Episode)
		assetID := "asset-ep-" + string(rune('0'+body.Episode))
		eventLog = append(eventLog, "init:"+assetID)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"asset_id":   assetID,
			"episode_id": "ep-id-" + assetID,
			"s3_prefix":  "media/med-1/hls/" + assetID + "/",
		})
	})
	mux.HandleFunc("POST /api/worker/hls/complete", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			TaskID   string               `json:"task_id"`
			AssetID  string               `json:"asset_id"`
			Manifest transcode.ManifestV1 `json:"manifest"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		completeCount++
		eventLog = append(eventLog, "complete:"+body.AssetID)
		if body.Manifest.SchemaVersion != 1 || body.Manifest.ContainerFormat != "fmp4" {
			t.Errorf("invalid manifest in HLSComplete: %+v", body.Manifest)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"asset_id":  body.AssetID,
			"status":    "ready",
			"published": true,
		})
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	bc := backend.New(srv.URL, "secret", testLogger())
	if err := bc.Register(context.Background(), "w1"); err != nil {
		t.Fatalf("register: %v", err)
	}

	tmp := t.TempDir()
	paths := []string{
		"Show.S01E02.1080p.mkv",
		"Show.S01E01.1080p.mkv",
	}
	sizes := []int64{1000, 1000}
	cat := media.Classify(paths, sizes, nil)

	cfg := &config.Config{
		StagingDir:                 tmp,
		StateDir:                   tmp,
		TranscodeEnabled:           true,
		WorkerHLSEnabled:           true,
		TranscodeUploadConcurrency: 6,
		HLSLayout:                  "catalog",
	}
	state := &TaskState{}
	tr := newTaskRunner(cfg, bc, nil, nil, &backend.Task{TaskID: "tsk_1", MediaTitle: "My Show"}, state, testLogger())
	tr.catalog = cat
	tr.groups = cat.RankedGroups()

	tr.compileFn = func(_ context.Context, spec transcode.EpisodeSpec) (*transcode.CompileResult, error) {
		eventLog = append(eventLog, "compile:"+filepath.Base(spec.SourcePath))
		if err := os.MkdirAll(spec.OutDir, 0o755); err != nil {
			return nil, err
		}
		_ = os.WriteFile(filepath.Join(spec.OutDir, "master.m3u8"), []byte("#EXTM3U\n#EXT-X-VERSION:7\n"), 0o644)
		m := &transcode.ManifestV1{
			SchemaVersion:   1,
			Packager:        "seans-worker",
			ContainerFormat: "fmp4",
			MasterKey:       "master.m3u8",
		}
		if _, err := transcode.BuildAndWriteManifest(spec.OutDir, m, true); err != nil {
			return nil, err
		}
		return &transcode.CompileResult{OutDir: spec.OutDir, Manifest: m, MasterPath: filepath.Join(spec.OutDir, "master.m3u8")}, nil
	}
	tr.uploadDirFn = func(_ context.Context, localDir, destPrefix, excludePattern string, _ int, _ int, _ string) error {
		if excludePattern != "manifest.json" {
			t.Errorf("expected excludePattern=manifest.json, got %q", excludePattern)
		}
		eventLog = append(eventLog, "copy:"+destPrefix)
		return nil
	}
	tr.uploadFileFn = func(_ context.Context, localPath, destKey string, _ int, _ string) error {
		if filepath.Base(localPath) != "manifest.json" || !strings.HasSuffix(destKey, "/manifest.json") {
			t.Errorf("expected manifest.json uploaded last, got local=%s key=%s", localPath, destKey)
		}
		eventLog = append(eventLog, "copyto:"+destKey)
		return nil
	}

	tr.startHLSWorker(context.Background())
	if err := tr.stopHLSWorker(true); err != nil {
		t.Fatalf("HLS worker failed: %v", err)
	}

	if len(initOrder) != 2 || initOrder[0] != 1 || initOrder[1] != 2 {
		t.Fatalf("expected episodes compiled in ranked order [1, 2], got %v", initOrder)
	}
	if completeCount != 2 {
		t.Errorf("completeCount=%d want 2", completeCount)
	}

	// Verify strict per-episode ordering: init -> compile -> copy (excl manifest) -> copyto (manifest.json) -> complete.
	wantSeq := []string{
		"init:asset-ep-1",
		"compile:Show.S01E01.1080p.mkv",
		"copy:media/med-1/hls/asset-ep-1/",
		"copyto:media/med-1/hls/asset-ep-1/manifest.json",
		"complete:asset-ep-1",
		"init:asset-ep-2",
		"compile:Show.S01E02.1080p.mkv",
		"copy:media/med-1/hls/asset-ep-2/",
		"copyto:media/med-1/hls/asset-ep-2/manifest.json",
		"complete:asset-ep-2",
	}
	if strings.Join(eventLog, "|") != strings.Join(wantSeq, "|") {
		t.Errorf("event order mismatch:\ngot:  %v\nwant: %v", eventLog, wantSeq)
	}

	snap := state.Snapshot()
	if snap.HLSEpisodesDone != 2 || len(snap.HLSAssets) != 2 {
		t.Errorf("state done=%d assets=%+v want done=2 assets=2", snap.HLSEpisodesDone, snap.HLSAssets)
	}
}

func TestProcessEpisodeHLS_LegacyLayoutSkipsBackendInit(t *testing.T) {
	tmp := t.TempDir()
	cfg := &config.Config{
		StagingDir:                 tmp,
		StateDir:                   tmp,
		TranscodeEnabled:           true,
		WorkerHLSEnabled:           true,
		TranscodeUploadConcurrency: 4,
		HLSLayout:                  "legacy",
	}
	state := &TaskState{}
	tr := newTaskRunner(cfg, nil, nil, nil, &backend.Task{TaskID: "tsk_leg", MediaTitle: "Film"}, state, testLogger())
	tr.groups = []*media.EpisodeGroup{
		{
			Key:     media.EpisodeKey{MovieYear: 2024},
			Primary: &media.FileMeta{Path: "film.mkv", Name: "film.mkv", IsMovie: true, MovieYear: 2024},
		},
	}
	var gotPrefix, gotManifestKey string
	tr.compileFn = func(_ context.Context, spec transcode.EpisodeSpec) (*transcode.CompileResult, error) {
		_ = os.MkdirAll(spec.OutDir, 0o755)
		m := &transcode.ManifestV1{SchemaVersion: 1, ContainerFormat: "fmp4"}
		_, _ = transcode.BuildAndWriteManifest(spec.OutDir, m, false)
		return &transcode.CompileResult{OutDir: spec.OutDir, Manifest: m}, nil
	}
	tr.uploadDirFn = func(_ context.Context, _ string, destPrefix, _ string, _ int, _ int, _ string) error {
		gotPrefix = destPrefix
		return nil
	}
	tr.uploadFileFn = func(_ context.Context, _ string, destKey string, _ int, _ string) error {
		gotManifestKey = destKey
		return nil
	}

	if err := tr.processEpisodeHLS(context.Background(), 0, tr.groups[0]); err != nil {
		t.Fatalf("legacy processEpisodeHLS: %v", err)
	}
	if gotPrefix != "users/tsk_leg/hls/ep_000/" {
		t.Errorf("prefix=%q want users/tsk_leg/hls/ep_000/", gotPrefix)
	}
	if gotManifestKey != "users/tsk_leg/hls/ep_000/manifest.json" {
		t.Errorf("manifestKey=%q want users/tsk_leg/hls/ep_000/manifest.json", gotManifestKey)
	}
}

func TestEpisodeDisplayTitleAndJoinS3Key(t *testing.T) {
	g := &media.EpisodeGroup{Key: media.EpisodeKey{Season: 1, Episode: 3, EpisodeSub: 50}}
	if got := episodeDisplayTitle("Frieren", g); got != "Frieren S01E03.5" {
		t.Errorf("title=%q want Frieren S01E03.5", got)
	}
	if got := joinS3Key("media/m1/hls/a1", "manifest.json"); got != "media/m1/hls/a1/manifest.json" {
		t.Errorf("joinS3Key=%q", got)
	}
	if got := joinS3Key("media/m1/hls/a1/", "/manifest.json"); got != "media/m1/hls/a1/manifest.json" {
		t.Errorf("joinS3Key slash=%q", got)
	}
}

func TestBuildEpisodeSpec_RejectsPathTraversal(t *testing.T) {
	tr := &taskRunner{
		cfg:  &config.Config{StagingDir: t.TempDir()},
		task: &backend.Task{TaskID: "tsk_safe", MediaTitle: "Show"},
	}
	g := &media.EpisodeGroup{
		Key:     media.EpisodeKey{Season: 1, Episode: 1},
		Primary: &media.FileMeta{Path: "Show/ep01.mkv", Name: "ep01.mkv"},
		Subtitles: []*media.FileMeta{
			{Path: "../../etc/passwd.srt", Language: "ru"},
			{Path: "Subs/valid.srt", Language: "en"},
		},
		ExternalAudio: []*media.FileMeta{
			{Path: "../outside.flac", Language: "ru"},
		},
		Fonts: []*media.FileMeta{
			{Path: "../escape.ttf"},
			{Path: "Fonts/ok.ttf"},
		},
	}
	spec := tr.buildEpisodeSpec(g, t.TempDir())
	if len(spec.ExternalSubs) != 1 || !strings.HasSuffix(spec.ExternalSubs[0].Path, filepath.FromSlash("Subs/valid.srt")) {
		t.Errorf("expected only valid subtitle inside staging root, got %+v", spec.ExternalSubs)
	}
	if len(spec.ExternalAudio) != 0 {
		t.Errorf("expected traversal audio to be dropped, got %+v", spec.ExternalAudio)
	}
	if len(spec.ExternalFonts) != 1 || !strings.HasSuffix(spec.ExternalFonts[0], filepath.FromSlash("Fonts/ok.ttf")) {
		t.Errorf("expected only valid font inside staging root, got %+v", spec.ExternalFonts)
	}
}
