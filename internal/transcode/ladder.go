package transcode

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

type VideoCodec string

const (
	CodecH264 VideoCodec = "h264"
	CodecHEVC VideoCodec = "hevc"
)

type Profile string

const (
	ProfileAuto       Profile = "auto"
	ProfileSDR        Profile = "sdr"
	ProfileHDRToSDR   Profile = "hdr_to_sdr"
	ProfileAnime10Bit Profile = "anime_10bit"
)

// Rung defines one ABR video rendition in the fMP4 HLS v7 ladder.
type Rung struct {
	Name         string     // 240p | 480p | 720p | 1080p | 1440p | 2160p
	Width        int        // even pixel width
	Height       int        // even pixel height
	Codec        VideoCodec // h264 | hevc
	ProfileLevel string     // e.g. high@4.1, main@4.1, main10@5.1
	AvgRate      string     // e.g. 5000k
	MaxRate      string     // e.g. 6250k
	BufSize      string     // e.g. 10000k
	AvgRateBps   int64
	MaxRateBps   int64
	BufSizeBps   int64
}

func (r Rung) Validate() error {
	if r.Name == "" {
		return fmt.Errorf("rung name is required")
	}
	if r.Codec != CodecH264 && r.Codec != CodecHEVC {
		return fmt.Errorf("rung %s: unsupported codec %q", r.Name, r.Codec)
	}
	if r.Width <= 0 || r.Height <= 0 || r.Width%2 != 0 || r.Height%2 != 0 {
		return fmt.Errorf("rung %s: invalid non-even dimensions %dx%d", r.Name, r.Width, r.Height)
	}
	if r.AvgRate == "" || r.MaxRate == "" || r.BufSize == "" {
		return fmt.Errorf("rung %s: bitrate fields must be non-empty", r.Name)
	}
	return nil
}

// ProfileName extracts the FFmpeg profile token (high | main | main10) from ProfileLevel.
func (r Rung) ProfileName() string {
	pl := strings.ToLower(strings.TrimSpace(r.ProfileLevel))
	if idx := strings.Index(pl, "@"); idx >= 0 {
		return pl[:idx]
	}
	if r.Codec == CodecHEVC {
		return "main"
	}
	return "high"
}

// LevelOnly extracts the level token (e.g. "4.1") from ProfileLevel.
func (r Rung) LevelOnly() string {
	pl := strings.TrimSpace(r.ProfileLevel)
	if idx := strings.Index(pl, "@"); idx >= 0 {
		return pl[idx+1:]
	}
	return "4.1"
}

// VariantName returns the S3 directory / manifest variant name for this rung.
// H.264 uses "1080p"; HEVC uses "1080p_hevc" when hybrid or "1080p" when HEVC-only.
func (r Rung) VariantName(hevcOnly bool) string {
	if r.Codec == CodecHEVC && !hevcOnly {
		return r.Name + "_hevc"
	}
	return r.Name
}

func formatKbps(bps int64) string {
	if bps < 1000 {
		bps = 1000
	}
	return fmt.Sprintf("%dk", (bps+500)/1000)
}

// BaseLadder returns the canonical ABR ladder for the given codec and profile.
func BaseLadder(codec VideoCodec, profile Profile, include4K bool) []Rung {
	if codec == "" {
		codec = CodecH264
	}
	if codec == CodecHEVC {
		rungs := []Rung{
			{Name: "240p", Width: 426, Height: 240, Codec: CodecHEVC, ProfileLevel: "main@3.0", AvgRate: "240k", MaxRate: "300k", BufSize: "480k", AvgRateBps: 240_000, MaxRateBps: 300_000, BufSizeBps: 480_000},
			{Name: "480p", Width: 854, Height: 480, Codec: CodecHEVC, ProfileLevel: "main@3.1", AvgRate: "700k", MaxRate: "900k", BufSize: "1400k", AvgRateBps: 700_000, MaxRateBps: 900_000, BufSizeBps: 1_400_000},
			{Name: "720p", Width: 1280, Height: 720, Codec: CodecHEVC, ProfileLevel: "main@4.0", AvgRate: "1700k", MaxRate: "2100k", BufSize: "3400k", AvgRateBps: 1_700_000, MaxRateBps: 2_100_000, BufSizeBps: 3_400_000},
			{Name: "1080p", Width: 1920, Height: 1080, Codec: CodecHEVC, ProfileLevel: "main@4.1", AvgRate: "3000k", MaxRate: "3800k", BufSize: "6000k", AvgRateBps: 3_000_000, MaxRateBps: 3_800_000, BufSizeBps: 6_000_000},
		}
		if include4K {
			rungs = append(rungs,
				Rung{Name: "1440p", Width: 2560, Height: 1440, Codec: CodecHEVC, ProfileLevel: "main10@5.0", AvgRate: "5500k", MaxRate: "7000k", BufSize: "11000k", AvgRateBps: 5_500_000, MaxRateBps: 7_000_000, BufSizeBps: 11_000_000},
				Rung{Name: "2160p", Width: 3840, Height: 2160, Codec: CodecHEVC, ProfileLevel: "main10@5.1", AvgRate: "9500k", MaxRate: "12000k", BufSize: "19000k", AvgRateBps: 9_500_000, MaxRateBps: 12_000_000, BufSizeBps: 19_000_000},
			)
		}
		return rungs
	}

	// H.264 High ladder (anime_10bit boosts average bitrate +25% for gradients / fine line art).
	avg1080 := int64(5_000_000)
	if profile == ProfileAnime10Bit {
		avg1080 = 6_250_000
	}
	max1080 := avg1080 * 125 / 100
	buf1080 := avg1080 * 2

	rungs := []Rung{
		{Name: "240p", Width: 426, Height: 240, Codec: CodecH264, ProfileLevel: "high@3.0", AvgRate: "400k", MaxRate: "500k", BufSize: "800k", AvgRateBps: 400_000, MaxRateBps: 500_000, BufSizeBps: 800_000},
		{Name: "480p", Width: 854, Height: 480, Codec: CodecH264, ProfileLevel: "high@3.1", AvgRate: "1200k", MaxRate: "1500k", BufSize: "2400k", AvgRateBps: 1_200_000, MaxRateBps: 1_500_000, BufSizeBps: 2_400_000},
		{Name: "720p", Width: 1280, Height: 720, Codec: CodecH264, ProfileLevel: "high@4.0", AvgRate: "2800k", MaxRate: "3500k", BufSize: "5600k", AvgRateBps: 2_800_000, MaxRateBps: 3_500_000, BufSizeBps: 5_600_000},
		{Name: "1080p", Width: 1920, Height: 1080, Codec: CodecH264, ProfileLevel: "high@4.1", AvgRate: formatKbps(avg1080), MaxRate: formatKbps(max1080), BufSize: formatKbps(buf1080), AvgRateBps: avg1080, MaxRateBps: max1080, BufSizeBps: buf1080},
	}
	if include4K {
		rungs = append(rungs,
			Rung{Name: "1440p", Width: 2560, Height: 1440, Codec: CodecH264, ProfileLevel: "high@5.0", AvgRate: "9000k", MaxRate: "11200k", BufSize: "18000k", AvgRateBps: 9_000_000, MaxRateBps: 11_200_000, BufSizeBps: 18_000_000},
			Rung{Name: "2160p", Width: 3840, Height: 2160, Codec: CodecH264, ProfileLevel: "high@5.1", AvgRate: "16000k", MaxRate: "20000k", BufSize: "32000k", AvgRateBps: 16_000_000, MaxRateBps: 20_000_000, BufSizeBps: 32_000_000},
		)
	}
	return rungs
}

// ComputeDimensions computes exact even (width, height) for targetH taking anamorphic SAR into account.
func ComputeDimensions(srcW, srcH, sarNum, sarDen, targetH int) (int, int) {
	if targetH <= 0 {
		targetH = 240
	}
	height := targetH
	if height%2 != 0 {
		height++
	}

	sarN, sarD := sarNum, sarDen
	if sarN <= 0 || sarD <= 0 {
		sarN, sarD = 1, 1
	}

	dar := 16.0 / 9.0
	if srcW > 0 && srcH > 0 {
		dar = (float64(srcW) * float64(sarN)) / (float64(srcH) * float64(sarD))
	}
	width := 2 * int(math.Round((float64(height)*dar)/2.0))
	if width < 2 {
		width = 2
	}
	return width, height
}

// EffectiveDimensions returns the display dimensions after applying SAR.
func EffectiveDimensions(srcW, srcH, sarNum, sarDen int) (effW, effH int) {
	if srcW <= 0 || srcH <= 0 {
		return 0, 0
	}
	sarN, sarD := sarNum, sarDen
	if sarN <= 0 || sarD <= 0 {
		sarN, sarD = 1, 1
	}
	effW = int(math.Round(float64(srcW) * float64(sarN) / float64(sarD)))
	if effW < 2 {
		effW = 2
	}
	return effW, srcH
}

// CapLadder removes rungs that would upscale the source, computes exact even W×H with SAR,
// adjusts H.264 level for >30fps 1080p, and caps bitrates on low-bitrate sources.
func CapLadder(rungs []Rung, srcW, srcH, sarNum, sarDen int, srcBitrateBps int64, fps float64) []Rung {
	if len(rungs) == 0 {
		return nil
	}
	effW, effH := EffectiveDimensions(srcW, srcH, sarNum, sarDen)
	if effW <= 0 || effH <= 0 {
		effW, effH = 1920, 1080
	}

	var out []Rung
	for _, r := range rungs {
		if r.Height > effH {
			continue
		}
		w, h := ComputeDimensions(srcW, srcH, sarNum, sarDen, r.Height)
		// Ensure we never upscale either width or height beyond effective source dimensions.
		if w > effW && effW >= 2 {
			w = effW - (effW % 2)
			if w < 2 {
				w = 2
			}
		}
		r.Width = w
		r.Height = h

		if r.Codec == CodecH264 && r.Height == 1080 && fps > 30.0 {
			r.ProfileLevel = "high@4.2"
		}

		// Low-bitrate source protection: avoid bloating a low-bitrate rip with a much higher target bitrate.
		if srcBitrateBps >= 600_000 && r.AvgRateBps > srcBitrateBps*13/10 {
			capped := srcBitrateBps
			if capped < 300_000 {
				capped = 300_000
			}
			r.AvgRateBps = capped
			r.MaxRateBps = capped * 125 / 100
			r.BufSizeBps = capped * 2
			r.AvgRate = formatKbps(r.AvgRateBps)
			r.MaxRate = formatKbps(r.MaxRateBps)
			r.BufSize = formatKbps(r.BufSizeBps)
		}

		out = append(out, r)
	}

	// Guarantee at least one rung even for sub-240p sources (e.g. small synthetic clips).
	if len(out) == 0 {
		base := rungs[0]
		targetH := effH
		if targetH%2 != 0 {
			targetH--
		}
		if targetH < 2 {
			targetH = 2
		}
		w, h := ComputeDimensions(srcW, srcH, sarNum, sarDen, targetH)
		if w > effW && effW >= 2 {
			w = effW - (effW % 2)
		}
		base.Width = w
		base.Height = h
		out = append(out, base)
	}

	return out
}

// FilterLadderByNames restricts rungs to those whose Name appears in allowed (preserving ascending order).
func FilterLadderByNames(rungs []Rung, allowed []string) []Rung {
	if len(allowed) == 0 {
		return rungs
	}
	set := make(map[string]bool, len(allowed))
	for _, n := range allowed {
		set[strings.ToLower(strings.TrimSpace(n))] = true
	}
	var out []Rung
	for _, r := range rungs {
		if set[strings.ToLower(r.Name)] {
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		return rungs
	}
	return out
}

// ResolveProfile resolves ProfileAuto using probed source HDR/10-bit metadata and optional media hint.
func ResolveProfile(configured Profile, src SourceProbe, mediaHint string) Profile {
	switch Profile(strings.ToLower(strings.TrimSpace(string(configured)))) {
	case ProfileSDR:
		return ProfileSDR
	case ProfileHDRToSDR:
		return ProfileHDRToSDR
	case ProfileAnime10Bit:
		return ProfileAnime10Bit
	}

	// Auto mode: HDR10 / HLG always takes precedence so we never pass HDR through as SDR.
	if src.Video.IsHDR {
		return ProfileHDRToSDR
	}
	if src.Video.Is10Bit && (strings.EqualFold(mediaHint, "anime") || strings.EqualFold(src.Video.ColorSpace, "bt2020nc")) {
		return ProfileAnime10Bit
	}
	return ProfileSDR
}

// ComputeGOP computes keyframe interval G = ceil(fps * segmentSec), minimum 1.
func ComputeGOP(fps float64, segmentSec int) int {
	if segmentSec <= 0 {
		segmentSec = 4
	}
	if fps <= 0 {
		fps = 24.0
	}
	g := int(math.Ceil(fps * float64(segmentSec)))
	if g < 1 {
		g = 1
	}
	return g
}

// ParseBitrate parses bitrate strings like "5000k", "6.5M", "160000" into bits per second.
func ParseBitrate(s string) (int64, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return 0, fmt.Errorf("empty bitrate")
	}
	mult := float64(1)
	switch {
	case strings.HasSuffix(s, "k"):
		mult = 1_000
		s = strings.TrimSuffix(s, "k")
	case strings.HasSuffix(s, "m"):
		mult = 1_000_000
		s = strings.TrimSuffix(s, "m")
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("invalid bitrate %q", s)
	}
	return int64(math.Round(v * mult)), nil
}
