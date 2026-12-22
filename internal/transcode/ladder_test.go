package transcode

import (
	"testing"
)

func TestComputeDimensions(t *testing.T) {
	tests := []struct {
		name         string
		srcW, srcH   int
		sarN, sarD   int
		targetH      int
		wantW, wantH int
	}{
		{"1080p 16:9 -> 240p", 1920, 1080, 1, 1, 240, 426, 240},
		{"1080p 16:9 -> 480p", 1920, 1080, 1, 1, 480, 854, 480},
		{"1080p 16:9 -> 720p", 1920, 1080, 1, 1, 720, 1280, 720},
		{"1080p 16:9 -> 1080p", 1920, 1080, 1, 1, 1080, 1920, 1080},
		{"anamorphic 1440x1080 SAR 4:3 -> 1080p", 1440, 1080, 4, 3, 1080, 1920, 1080},
		{"anamorphic 1440x1080 SAR 4:3 -> 720p", 1440, 1080, 4, 3, 720, 1280, 720},
		{"cinemascope 1920x800 -> 800", 1920, 800, 1, 1, 800, 1920, 800},
		{"portrait 1080x1920 -> 720p", 1080, 1920, 1, 1, 720, 406, 720},
		{"odd target height rounds up to even", 1920, 1080, 0, 0, 721, 1284, 722},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, h := ComputeDimensions(tt.srcW, tt.srcH, tt.sarN, tt.sarD, tt.targetH)
			if w != tt.wantW || h != tt.wantH {
				t.Errorf("got %dx%d want %dx%d", w, h, tt.wantW, tt.wantH)
			}
			if w%2 != 0 || h%2 != 0 {
				t.Errorf("dimensions not even: %dx%d", w, h)
			}
		})
	}
}

func TestCapLadder(t *testing.T) {
	// 720p source must not upscale to 1080p.
	rungs720 := CapLadder(BaseLadder(CodecH264, ProfileSDR, false), 1280, 720, 1, 1, 0, 24.0)
	if len(rungs720) != 3 {
		t.Fatalf("720p cap len=%d want 3 (240p/480p/720p)", len(rungs720))
	}
	if rungs720[len(rungs720)-1].Height != 720 || rungs720[len(rungs720)-1].Width != 1280 {
		t.Errorf("top rung=%dx%d want 1280x720", rungs720[len(rungs720)-1].Width, rungs720[len(rungs720)-1].Height)
	}

	// Anamorphic 1440x1080 SAR 4:3 preserves full 1080p (1920x1080).
	rungsAnam := CapLadder(BaseLadder(CodecH264, ProfileSDR, false), 1440, 1080, 4, 3, 0, 60.0)
	if len(rungsAnam) != 4 {
		t.Fatalf("anamorphic len=%d want 4", len(rungsAnam))
	}
	top := rungsAnam[len(rungsAnam)-1]
	if top.Width != 1920 || top.Height != 1080 {
		t.Errorf("anamorphic top=%dx%d want 1920x1080", top.Width, top.Height)
	}
	if top.ProfileLevel != "high@4.2" {
		t.Errorf("60fps 1080p level=%q want high@4.2", top.ProfileLevel)
	}

	// Low-bitrate 720p source (1000 kbps) caps 720p avg bitrate down from 2800k.
	rungsLowBR := CapLadder(BaseLadder(CodecH264, ProfileSDR, false), 1280, 720, 1, 1, 1_000_000, 24.0)
	topLow := rungsLowBR[len(rungsLowBR)-1]
	if topLow.AvgRateBps > 1_000_000 {
		t.Errorf("low-bitrate protection failed: AvgRateBps=%d want <= 1000000", topLow.AvgRateBps)
	}

	// Sub-240p source (180p) still produces 1 rung at even source dimensions.
	rungs180 := CapLadder(BaseLadder(CodecH264, ProfileSDR, false), 320, 180, 1, 1, 200_000, 24.0)
	if len(rungs180) != 1 || rungs180[0].Width != 320 || rungs180[0].Height != 180 {
		t.Fatalf("180p cap=%+v want single 320x180 rung", rungs180)
	}
}

func TestResolveProfileAndAnimeBitrate(t *testing.T) {
	hdr := SourceProbe{Video: VideoStreamInfo{IsHDR: true, HDRKind: "hdr10", PixFmt: "yuv420p10le"}}
	if got := ResolveProfile(ProfileAuto, hdr, "anime"); got != ProfileHDRToSDR {
		t.Errorf("auto HDR -> %q want hdr_to_sdr", got)
	}
	if got := ResolveProfile(ProfileSDR, hdr, "movie"); got != ProfileSDR {
		t.Errorf("explicit sdr -> %q want sdr", got)
	}

	anime := SourceProbe{Video: VideoStreamInfo{IsHDR: false, Is10Bit: true, PixFmt: "yuv420p10le", ColorSpace: "bt709"}}
	if got := ResolveProfile(ProfileAuto, anime, "anime"); got != ProfileAnime10Bit {
		t.Errorf("auto 10-bit anime -> %q want anime_10bit", got)
	}

	sdr8 := SourceProbe{Video: VideoStreamInfo{IsHDR: false, Is10Bit: false, PixFmt: "yuv420p"}}
	if got := ResolveProfile(ProfileAuto, sdr8, "movie"); got != ProfileSDR {
		t.Errorf("auto SDR -> %q want sdr", got)
	}

	// Anime 10-bit boosts 1080p H.264 bitrate by +25%.
	std := BaseLadder(CodecH264, ProfileSDR, false)[3]
	ani := BaseLadder(CodecH264, ProfileAnime10Bit, false)[3]
	if ani.AvgRateBps <= std.AvgRateBps {
		t.Errorf("expected anime 1080p avg bitrate (%d) > standard (%d)", ani.AvgRateBps, std.AvgRateBps)
	}
}
