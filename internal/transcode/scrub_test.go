package transcode

import (
	"strings"
	"testing"
)

func TestComputeScrubParams(t *testing.T) {
	// 1-second clip: no 2s skip, 1 thumb, 1 sprite.
	short := ComputeScrubParams(1.0)
	if short.SkipStartSec != 0 || short.ThumbCount != 1 || short.SpriteCount != 1 {
		t.Errorf("1s clip params=%+v", short)
	}

	// 24-minute anime episode (1421.482s): skip 2s, interval = round(14.21)=14s.
	anime := ComputeScrubParams(1421.482)
	if anime.SkipStartSec != 2.0 || anime.IntervalSec != 14 {
		t.Errorf("anime params=%+v want skip=2 interval=14", anime)
	}

	// 2-hour movie (7200s): interval clamped to 30s -> ~241 thumbs -> 10 sprites.
	movie := ComputeScrubParams(7200.0)
	if movie.IntervalSec != 30 || movie.SpriteCount != 10 {
		t.Errorf("movie params=%+v want interval=30 sprites=10", movie)
	}
}

func TestRenderThumbnailsVTT(t *testing.T) {
	p := ScrubParams{
		TileWidth:   320,
		TileHeight:  180,
		Columns:     5,
		Rows:        5,
		IntervalSec: 10,
		ThumbCount:  26, // crosses 25-tile boundary into sprite_001.jpg
		DurationSec: 260.0,
	}
	vtt := RenderThumbnailsVTT(p, "jpg")
	if !strings.HasPrefix(vtt, "WEBVTT\n\n") {
		t.Fatalf("missing WEBVTT header:\n%s", vtt)
	}
	for _, want := range []string{
		"00:00:00.000 --> 00:00:10.000\nsprite_000.jpg#xywh=0,0,320,180",
		"00:00:10.000 --> 00:00:20.000\nsprite_000.jpg#xywh=320,0,320,180",
		"00:04:00.000 --> 00:04:10.000\nsprite_000.jpg#xywh=1280,720,320,180",
		"00:04:10.000 --> 00:04:20.000\nsprite_001.jpg#xywh=0,0,320,180",
	} {
		if !strings.Contains(vtt, want) {
			t.Errorf("thumbnails.vtt missing %q\n%s", want, vtt)
		}
	}
}
