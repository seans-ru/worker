package transcode

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	DefaultTileWidth  = 320
	DefaultTileHeight = 180
	DefaultAtlasCols  = 5
	DefaultAtlasRows  = 5
)

type ScrubParams struct {
	TileWidth    int
	TileHeight   int
	Columns      int
	Rows         int
	SkipStartSec float64
	IntervalSec  int
	ThumbCount   int
	SpriteCount  int
	DurationSec  float64
}

// ComputeScrubParams computes deterministic 5×5 scrub-preview atlas geometry per spec §2.5:
// skip 2s fade, interval = clamp(round(dur/100), 4, 30), tile = 320×180, grid = 5×5.
func ComputeScrubParams(durationSec float64) ScrubParams {
	if durationSec <= 0 {
		durationSec = 1.0
	}
	skipStart := 0.0
	if durationSec > 2.0 {
		skipStart = 2.0
	}

	interval := int(math.Round(durationSec / 100.0))
	if interval < 4 {
		interval = 4
	}
	if interval > 30 {
		interval = 30
	}

	var count int
	if durationSec <= 2.0 {
		count = 1
		interval = int(math.Ceil(durationSec))
		if interval < 1 {
			interval = 1
		}
	} else {
		count = int(math.Floor((durationSec-skipStart)/float64(interval))) + 1
		if count < 1 {
			count = 1
		}
	}

	tilesPerAtlas := DefaultAtlasCols * DefaultAtlasRows
	sprites := int(math.Ceil(float64(count) / float64(tilesPerAtlas)))
	if sprites < 1 {
		sprites = 1
	}

	return ScrubParams{
		TileWidth:    DefaultTileWidth,
		TileHeight:   DefaultTileHeight,
		Columns:      DefaultAtlasCols,
		Rows:         DefaultAtlasRows,
		SkipStartSec: skipStart,
		IntervalSec:  interval,
		ThumbCount:   count,
		SpriteCount:  sprites,
		DurationSec:  durationSec,
	}
}

// RenderThumbnailsVTT renders deterministic WebVTT cue entries referencing relative sprite_XXX.{ext}#xywh=x,y,w,h.
func RenderThumbnailsVTT(p ScrubParams, ext string) string {
	ext = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ext)), ".")
	if ext != "webp" {
		ext = "jpg"
	}
	cols := p.Columns
	if cols <= 0 {
		cols = DefaultAtlasCols
	}
	rows := p.Rows
	if rows <= 0 {
		rows = DefaultAtlasRows
	}
	tw := p.TileWidth
	if tw <= 0 {
		tw = DefaultTileWidth
	}
	th := p.TileHeight
	if th <= 0 {
		th = DefaultTileHeight
	}
	perAtlas := cols * rows
	intervalF := float64(p.IntervalSec)

	var b strings.Builder
	b.WriteString("WEBVTT\n\n")

	for i := 0; i < p.ThumbCount; i++ {
		startSec := float64(i) * intervalF
		endSec := float64(i+1) * intervalF
		if p.DurationSec > 0 {
			if startSec >= p.DurationSec && i > 0 {
				startSec = p.DurationSec
			}
			if endSec > p.DurationSec {
				endSec = p.DurationSec
			}
		}
		if endSec <= startSec {
			endSec = startSec + intervalF
		}

		spriteIdx := i / perAtlas
		inAtlas := i % perAtlas
		x := (inAtlas % cols) * tw
		y := (inAtlas / cols) * th

		b.WriteString(fmt.Sprintf("%s --> %s\n", formatVTTTime(startSec), formatVTTTime(endSec)))
		b.WriteString(fmt.Sprintf("sprite_%03d.%s#xywh=%d,%d,%d,%d\n\n", spriteIdx, ext, x, y, tw, th))
	}
	return b.String()
}

// GenerateScrub renders preview/sprite_XXX.{jpg|webp} and preview/thumbnails.vtt (plus optional preview/poster.jpg).
func GenerateScrub(
	ctx context.Context,
	ffmpegPath string,
	srcPath string,
	outPreviewDir string,
	durationSec float64,
	format string,
	generatePoster bool,
) (*ManifestPreview, error) {
	if ffmpegPath == "" {
		ffmpegPath = "ffmpeg"
	}
	if err := os.MkdirAll(outPreviewDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir preview: %w", err)
	}

	ext := "jpg"
	if strings.EqualFold(format, "webp") {
		ext = "webp"
	}

	params := ComputeScrubParams(durationSec)
	pattern := filepath.Join(outPreviewDir, "sprite_%03d."+ext)
	args := ScrubSpriteArgs(srcPath, pattern, params.IntervalSec, params.SkipStartSec, ext)
	out, err := exec.CommandContext(ctx, ffmpegPath, args...).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("generate scrub sprites: %w: %s", err, strings.TrimSpace(string(out)))
	}

	// Verify at least sprite_000 exists and collect all generated sprite keys on disk.
	var spriteKeys []string
	for i := 0; i < 500; i++ {
		name := fmt.Sprintf("sprite_%03d.%s", i, ext)
		if info, err := os.Stat(filepath.Join(outPreviewDir, name)); err == nil && info.Size() > 0 {
			spriteKeys = append(spriteKeys, "preview/"+name)
		} else {
			break
		}
	}
	if len(spriteKeys) == 0 {
		entries, _ := os.ReadDir(outPreviewDir)
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return nil, fmt.Errorf("scrub sprite generation produced no sprite files (dir=%v, args=%v, out=%s)", names, args, strings.TrimSpace(string(out)))
	}

	vttContent := RenderThumbnailsVTT(params, ext)
	vttPath := filepath.Join(outPreviewDir, "thumbnails.vtt")
	if err := os.WriteFile(vttPath, []byte(vttContent), 0o644); err != nil {
		return nil, fmt.Errorf("write thumbnails.vtt: %w", err)
	}

	var posterKey *string
	if generatePoster {
		seek := params.SkipStartSec
		if seek <= 0 && durationSec > 0.2 {
			seek = 0.1
		}
		posterPath := filepath.Join(outPreviewDir, "poster.jpg")
		pArgs := PosterFrameArgs(srcPath, posterPath, seek)
		if err := exec.CommandContext(ctx, ffmpegPath, pArgs...).Run(); err == nil {
			if info, serr := os.Stat(posterPath); serr == nil && info.Size() > 0 {
				pk := "preview/poster.jpg"
				posterKey = &pk
			}
		}
	}

	return &ManifestPreview{
		VTTKey:      "preview/thumbnails.vtt",
		SpriteKeys:  spriteKeys,
		PosterKey:   posterKey,
		IntervalSec: float64(params.IntervalSec),
		TileWidth:   params.TileWidth,
		TileHeight:  params.TileHeight,
		Columns:     params.Columns,
		Rows:        params.Rows,
		ThumbCount:  params.ThumbCount,
	}, nil
}
