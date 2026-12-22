package transcode

import (
	"testing"
)

func TestParseSourceProbe_ComplexMetadata(t *testing.T) {
	fullJSON := `{
		"streams": [
			{
				"index": 0,
				"codec_type": "video",
				"codec_name": "hevc",
				"profile": "Main 10",
				"pix_fmt": "yuv420p10le",
				"width": 1440,
				"height": 1080,
				"sample_aspect_ratio": "4:3",
				"r_frame_rate": "24000/1001",
				"avg_frame_rate": "23980/1000",
				"color_space": "bt2020nc",
				"color_transfer": "smpte2084",
				"color_primaries": "bt2020",
				"color_range": "tv",
				"duration": "1421.482000",
				"bit_rate": "8400000",
				"disposition": {"default": 1}
			},
			{
				"index": 1,
				"codec_type": "audio",
				"codec_name": "flac",
				"channels": 2,
				"sample_rate": "48000",
				"bit_rate": "900000",
				"disposition": {"default": 1},
				"tags": {"language": "jpn", "title": "Original"}
			},
			{
				"index": 2,
				"codec_type": "subtitle",
				"codec_name": "ass",
				"disposition": {"default": 1},
				"tags": {"language": "rus", "title": "Rus Full"}
			},
			{
				"index": 3,
				"codec_type": "subtitle",
				"codec_name": "hdmv_pgs_subtitle",
				"tags": {"language": "eng"}
			},
			{
				"index": 4,
				"codec_type": "attachment",
				"tags": {"filename": "NotoSans-Regular.ttf", "mimetype": "font/ttf"}
			}
		],
		"format": {
			"filename": "frieren.mkv",
			"format_name": "matroska,webm",
			"duration": "1421.482000",
			"size": "1481234567",
			"bit_rate": "8334000"
		},
		"chapters": [
			{"start_time": "0.000000", "end_time": "90.000000", "tags": {"title": "Opening"}}
		]
	}`

	// Packets with jittery durations (>5% from median) -> VFR.
	packetsJSON := `{
		"packets": [
			{"pts_time": "0.0", "duration_time": "0.0417"},
			{"pts_time": "0.0417", "duration_time": "0.0417"},
			{"pts_time": "0.0834", "duration_time": "0.0833"},
			{"pts_time": "0.1667", "duration_time": "0.0417"},
			{"pts_time": "0.2084", "duration_time": "0.0417"}
		]
	}`

	p, err := ParseSourceProbe([]byte(fullJSON), []byte(packetsJSON), "frieren.mkv", 1481234567)
	if err != nil {
		t.Fatalf("ParseSourceProbe: %v", err)
	}
	if !p.Video.IsVFR {
		t.Error("expected VFR=true")
	}
	if p.Video.CFR != "24000/1001" {
		t.Errorf("CFR=%q want 24000/1001", p.Video.CFR)
	}
	if !p.Video.IsHDR || p.Video.HDRKind != "hdr10" {
		t.Errorf("HDR=%v kind=%q want hdr10", p.Video.IsHDR, p.Video.HDRKind)
	}
	if !p.Video.Is10Bit {
		t.Error("expected Is10Bit=true")
	}
	if p.Video.SARNum != 4 || p.Video.SARDen != 3 {
		t.Errorf("SAR=%d:%d want 4:3", p.Video.SARNum, p.Video.SARDen)
	}
	if p.DurationMs != 1421482 {
		t.Errorf("DurationMs=%d want 1421482", p.DurationMs)
	}
	if len(p.Audio) != 1 || p.Audio[0].Language != "jpn" {
		t.Errorf("Audio=%+v", p.Audio)
	}
	if len(p.Subtitles) != 2 || !p.Subtitles[1].IsBitmap || p.Subtitles[0].IsBitmap {
		t.Errorf("Subtitles=%+v", p.Subtitles)
	}
	if len(p.Attachments) != 1 || p.Attachments[0].Filename != "NotoSans-Regular.ttf" {
		t.Errorf("Attachments=%+v", p.Attachments)
	}
	if len(p.Chapters) != 1 || p.Chapters[0].Title != "Opening" {
		t.Errorf("Chapters=%+v", p.Chapters)
	}
}

func TestInitProbeRFC6381Strings(t *testing.T) {
	// H.264 High@3.1 -> avc1.64001f
	pAVC31 := &InitProbeResult{CodecName: "h264", Profile: "High", Level: 31}
	if got := pAVC31.AVCCodecString(); got != "avc1.64001f" {
		t.Errorf("High@3.1=%q want avc1.64001f", got)
	}

	// H.264 High@4.1 -> avc1.640029
	pAVC41 := &InitProbeResult{CodecName: "h264", Profile: "High", Level: 41}
	if got := pAVC41.AVCCodecString(); got != "avc1.640029" {
		t.Errorf("High@4.1=%q want avc1.640029", got)
	}

	// H.264 High@4.0 -> avc1.640028
	pAVC40 := &InitProbeResult{CodecName: "h264", Profile: "High", Level: 40}
	if got := pAVC40.AVCCodecString(); got != "avc1.640028" {
		t.Errorf("High@4.0=%q want avc1.640028", got)
	}

	// HEVC Main@4.1 (level_idc = 123) -> hvc1.1.6.L123.b0
	pHEVC41 := &InitProbeResult{CodecName: "hevc", Profile: "Main", Level: 123}
	if got := pHEVC41.HVCCodecString(); got != "hvc1.1.6.L123.b0" {
		t.Errorf("HEVC Main@4.1=%q want hvc1.1.6.L123.b0", got)
	}

	// HEVC Main10@5.1 (level_idc = 153) -> hvc1.2.4.L153.b0
	pHEVC51 := &InitProbeResult{CodecName: "hevc", Profile: "Main 10", Level: 153}
	if got := pHEVC51.HVCCodecString(); got != "hvc1.2.4.L153.b0" {
		t.Errorf("HEVC Main10@5.1=%q want hvc1.2.4.L153.b0", got)
	}

	// AAC-LC -> mp4a.40.2
	pAAC := &InitProbeResult{CodecName: "aac", Profile: "LC"}
	if got := pAAC.AudioCodecString(); got != "mp4a.40.2" {
		t.Errorf("AAC-LC=%q want mp4a.40.2", got)
	}
}
