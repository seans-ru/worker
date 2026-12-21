package transcode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildAndWriteManifest(t *testing.T) {
	outDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(outDir, "v", "1080p"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "master.m3u8"), []byte("#EXTM3U\n#EXT-X-VERSION:7\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "v", "1080p", "init.mp4"), []byte("init-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "v", "1080p", "seg_00000.m4s"), []byte("seg-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	m := &ManifestV1{
		Packager:           "seans-worker",
		CreatedAt:          "2026-12-21T12:00:00Z",
		ContainerFormat:    "fmp4",
		DurationMs:         4000,
		SegmentDurationSec: 4.0,
		Source: ManifestSource{
			Filename:   "ep01.mkv",
			SizeBytes:  1024,
			VideoCodec: "h264",
			PixFmt:     "yuv420p",
			Width:      1920,
			Height:     1080,
			FPS:        24.0,
			HDRKind:    "sdr",
		},
	}

	if _, err := BuildAndWriteManifest(outDir, m, true); err != nil {
		t.Fatalf("BuildAndWriteManifest: %v", err)
	}

	if m.SchemaVersion != 1 {
		t.Errorf("schema_version=%d want 1", m.SchemaVersion)
	}
	if m.ChecksumsKey == nil || *m.ChecksumsKey != "checksums.sha256" {
		t.Errorf("checksums_key=%v want checksums.sha256", m.ChecksumsKey)
	}
	if len(m.Files) != 3 {
		t.Fatalf("files=%d want 3 (master + init + seg)", len(m.Files))
	}
	if m.Files[0].Key != "master.m3u8" || m.Files[1].Key != "v/1080p/init.mp4" || m.Files[2].Key != "v/1080p/seg_00000.m4s" {
		t.Errorf("files not deterministically sorted: %+v", m.Files)
	}

	// Verify manifest.json parses cleanly back to ManifestV1.
	raw, err := os.ReadFile(filepath.Join(outDir, "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	var parsed ManifestV1
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal manifest.json: %v", err)
	}
	if parsed.SchemaVersion != 1 || parsed.ContainerFormat != "fmp4" || parsed.MasterKey != "master.m3u8" {
		t.Errorf("parsed manifest mismatch: %+v", parsed)
	}

	// Verify checksums.sha256 has 3 lines matching manifest files.
	ckRaw, err := os.ReadFile(filepath.Join(outDir, "checksums.sha256"))
	if err != nil {
		t.Fatalf("read checksums.sha256: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(ckRaw)), "\n")
	if len(lines) != 3 {
		t.Fatalf("checksums lines=%d want 3", len(lines))
	}
	if !strings.HasPrefix(lines[0], parsed.Files[0].SHA256+"  master.m3u8") {
		t.Errorf("checksums line 0=%q mismatch", lines[0])
	}
}
