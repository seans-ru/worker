package transcode

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const ManifestSchemaVersion = 1

// ManifestV1 is the canonical schema_version: 1 manifest.json shared between
// seans-worker, seans-client (Rust), and seans backend (FastAPI/Pydantic).
type ManifestV1 struct {
	SchemaVersion      int                     `json:"schema_version"`
	Packager           string                  `json:"packager"`
	CreatedAt          string                  `json:"created_at"`
	ContainerFormat    string                  `json:"container_format"`
	DurationMs         int64                   `json:"duration_ms"`
	SegmentDurationSec float64                 `json:"segment_duration_sec"`
	MasterKey          string                  `json:"master_key"`
	Source             ManifestSource          `json:"source"`
	Variants           []ManifestVariant       `json:"variants"`
	AudioTracks        []ManifestAudioTrack    `json:"audio_tracks"`
	SubtitleTracks     []ManifestSubtitleTrack `json:"subtitle_tracks"`
	SubtitleFonts      []ManifestFont          `json:"subtitle_fonts"`
	Preview            *ManifestPreview        `json:"preview"`
	Artwork            []ManifestArtwork       `json:"artwork,omitempty"`
	ChecksumsKey       *string                 `json:"checksums_key"`
	TotalSizeBytes     int64                   `json:"total_size_bytes"`
	Files              []ManifestFileEntry     `json:"files"`
}

type ManifestSource struct {
	Filename   string  `json:"filename"`
	SizeBytes  int64   `json:"size_bytes"`
	VideoCodec string  `json:"video_codec"`
	PixFmt     string  `json:"pix_fmt"`
	Width      int     `json:"width"`
	Height     int     `json:"height"`
	FPS        float64 `json:"fps"`
	HDRKind    string  `json:"hdr_kind"`
}

type ManifestVariant struct {
	Name             string  `json:"name"`
	Width            int     `json:"width"`
	Height           int     `json:"height"`
	Bandwidth        int64   `json:"bandwidth"`
	AverageBandwidth int64   `json:"average_bandwidth"`
	Codecs           string  `json:"codecs"`
	FPS              float64 `json:"fps"`
	PlaylistKey      string  `json:"playlist_key"`
	InitKey          string  `json:"init_key"`
	SegmentCount     int     `json:"segment_count"`
	TotalSizeBytes   int64   `json:"total_size_bytes"`
}

type ManifestAudioTrack struct {
	Slug           string   `json:"slug"`
	Language       string   `json:"language"`
	Label          string   `json:"label"`
	Flags          []string `json:"flags"`
	Codec          string   `json:"codec"`
	Codecs         string   `json:"codecs"`
	Channels       int      `json:"channels"`
	BitrateBps     int64    `json:"bitrate_bps"`
	IsDefault      bool     `json:"is_default"`
	PlaylistKey    string   `json:"playlist_key"`
	InitKey        string   `json:"init_key"`
	SegmentCount   int      `json:"segment_count"`
	TotalSizeBytes int64    `json:"total_size_bytes"`
}

type ManifestSubtitleTrack struct {
	Slug           string   `json:"slug"`
	Language       string   `json:"language"`
	Label          string   `json:"label"`
	Flags          []string `json:"flags"`
	IsDefault      bool     `json:"is_default"`
	IsForced       bool     `json:"is_forced"`
	VTTKey         *string  `json:"vtt_key"`
	ASSKey         *string  `json:"ass_key"`
	SRTKey         *string  `json:"srt_key"`
	HLSPlaylistKey *string  `json:"hls_playlist_key"`
	SizeBytes      int64    `json:"size_bytes"`
}

type ManifestFont struct {
	Name      string `json:"name"`
	Key       string `json:"key"`
	SizeBytes int64  `json:"size_bytes"`
}

type ManifestPreview struct {
	VTTKey      string   `json:"vtt_key"`
	SpriteKeys  []string `json:"sprite_keys"`
	PosterKey   *string  `json:"poster_key"`
	IntervalSec float64  `json:"interval_sec"`
	TileWidth   int      `json:"tile_width"`
	TileHeight  int      `json:"tile_height"`
	Columns     int      `json:"columns"`
	Rows        int      `json:"rows"`
	ThumbCount  int      `json:"thumb_count"`
}

type ManifestArtwork struct {
	Role      string `json:"role"`
	Key       string `json:"key"`
	SizeBytes int64  `json:"size_bytes"`
}

type ManifestFileEntry struct {
	Key       string `json:"key"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
}

// HashFileSHA256 computes the lowercase hex SHA-256 digest and byte size of a file.
func HashFileSHA256(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()

	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// CollectOutputFiles walks outDir, hashes every deliverable file (excluding manifest.json and checksums.sha256),
// and returns entries sorted lexicographically by forward-slash relative key.
func CollectOutputFiles(outDir string) ([]ManifestFileEntry, error) {
	var files []ManifestFileEntry
	err := filepath.WalkDir(outDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(outDir, p)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(rel)
		if key == "manifest.json" || key == "checksums.sha256" {
			return nil
		}
		digest, size, err := HashFileSHA256(p)
		if err != nil {
			return fmt.Errorf("hash %s: %w", key, err)
		}
		files = append(files, ManifestFileEntry{
			Key:       key,
			SizeBytes: size,
			SHA256:    digest,
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool {
		return files[i].Key < files[j].Key
	})
	return files, nil
}

// WriteChecksumsSHA256 writes "<sha256>  <rel_path>\n" sorted deterministically by key.
func WriteChecksumsSHA256(outDir string, files []ManifestFileEntry) error {
	sorted := make([]ManifestFileEntry, len(files))
	copy(sorted, files)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].Key < sorted[j].Key
	})
	var b strings.Builder
	for _, f := range sorted {
		b.WriteString(f.SHA256)
		b.WriteString("  ")
		b.WriteString(f.Key)
		b.WriteByte('\n')
	}
	return os.WriteFile(filepath.Join(outDir, "checksums.sha256"), []byte(b.String()), 0o644)
}

// BuildAndWriteManifest hashes every artifact in outDir, writes optional checksums.sha256,
// and writes manifest.json strictly LAST (atomic tmp+rename).
func BuildAndWriteManifest(outDir string, m *ManifestV1, writeChecksums bool) (*ManifestV1, error) {
	files, err := CollectOutputFiles(outDir)
	if err != nil {
		return nil, fmt.Errorf("collect output files: %w", err)
	}
	var totalSize int64
	for _, f := range files {
		totalSize += f.SizeBytes
	}

	m.SchemaVersion = ManifestSchemaVersion
	if m.ContainerFormat == "" {
		m.ContainerFormat = "fmp4"
	}
	if m.MasterKey == "" {
		m.MasterKey = "master.m3u8"
	}
	if writeChecksums {
		if err := WriteChecksumsSHA256(outDir, files); err != nil {
			return nil, fmt.Errorf("write checksums.sha256: %w", err)
		}
		ck := "checksums.sha256"
		m.ChecksumsKey = &ck
	} else {
		m.ChecksumsKey = nil
	}

	m.Files = files
	m.TotalSizeBytes = totalSize

	// Ensure deterministic non-nil slices for JSON serialization.
	if m.Variants == nil {
		m.Variants = []ManifestVariant{}
	}
	if m.AudioTracks == nil {
		m.AudioTracks = []ManifestAudioTrack{}
	}
	if m.SubtitleTracks == nil {
		m.SubtitleTracks = []ManifestSubtitleTrack{}
	}
	if m.SubtitleFonts == nil {
		m.SubtitleFonts = []ManifestFont{}
	}

	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal manifest: %w", err)
	}
	data = append(data, '\n')

	manifestPath := filepath.Join(outDir, "manifest.json")
	tmpPath := manifestPath + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0o644); err != nil {
		return nil, fmt.Errorf("write manifest tmp: %w", err)
	}
	if err := os.Rename(tmpPath, manifestPath); err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("rename manifest: %w", err)
	}
	return m, nil
}
