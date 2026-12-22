package transcode

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func requireFFmpeg(t *testing.T) (string, string) {
	t.Helper()
	ff, err1 := exec.LookPath("ffmpeg")
	fp, err2 := exec.LookPath("ffprobe")
	if err1 != nil || err2 != nil {
		t.Skip("ffmpeg or ffprobe not in PATH; skipping real integration test")
	}
	return ff, fp
}

func makeSyntheticVideo(t *testing.T, ffmpegPath, outMP4 string, withAudio bool) {
	t.Helper()
	args := []string{
		"-y", "-hide_banner", "-v", "error",
		"-f", "lavfi", "-i", "testsrc=size=320x180:rate=24:duration=1",
	}
	if withAudio {
		args = append(args, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=1")
		args = append(args, "-map", "0:v:0", "-map", "1:a:0", "-c:a", "aac", "-b:a", "96k")
	}
	args = append(args,
		"-vf", "setparams=color_primaries=bt709:color_trc=bt709:colorspace=bt709:range=limited,format=yuv420p",
		"-c:v", "libx264", "-profile:v", "high", "-level:v", "3.0",
		"-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709", "-color_range", "tv",
		"-movflags", "+faststart",
		outMP4,
	)
	if out, err := exec.Command(ffmpegPath, args...).CombinedOutput(); err != nil {
		t.Fatalf("generate synthetic video: %v\n%s", err, string(out))
	}
}

func TestCompileEpisode_RealFFmpegIntegration(t *testing.T) {
	ff, fp := requireFFmpeg(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	tmp := t.TempDir()
	srcVideo := filepath.Join(tmp, "ep01.mkv")
	// Generate real 1-second MKV with H.264 video + AAC audio.
	makeSyntheticVideo(t, ff, filepath.Join(tmp, "ep01.mp4"), true)
	if out, err := exec.Command(ff, "-y", "-hide_banner", "-v", "error", "-i", filepath.Join(tmp, "ep01.mp4"), "-c", "copy", srcVideo).CombinedOutput(); err != nil {
		t.Fatalf("remux to mkv: %v\n%s", err, string(out))
	}

	// Create an external Windows-1251 .srt subtitle to test encoding normalization end-to-end.
	srtPath := filepath.Join(tmp, "Subs", "Russian", "ep01.srt")
	if err := os.MkdirAll(filepath.Dir(srtPath), 0o755); err != nil {
		t.Fatal(err)
	}
	cp1251SRT := []byte("1\r\n00:00:00,100 --> 00:00:00,900\r\n\xCF\xF0\xE8\xE2\xE5\xF2, \xEC\xE8\xF0!\r\n")
	if err := os.WriteFile(srtPath, cp1251SRT, 0o644); err != nil {
		t.Fatal(err)
	}

	// Create an external .ass subtitle.
	assPath := filepath.Join(tmp, "Subs", "Eng_Signs", "ep01.ass")
	if err := os.MkdirAll(filepath.Dir(assPath), 0o755); err != nil {
		t.Fatal(err)
	}
	assContent := "[Script Info]\nScriptType: v4.00+\n[V4+ Styles]\nFormat: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, BorderStyle, Outline, Shadow, Alignment, MarginL, MarginR, MarginV, Encoding\nStyle: Default,Arial,20,&H00FFFFFF,&H000000FF,&H00000000,&H00000000,0,0,0,0,100,100,0,0,1,2,0,2,10,10,10,1\n[Events]\nFormat: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\nDialogue: 0,0:00:00.10,0:00:00.90,Default,,0,0,0,,Title Sign\n"
	if err := os.WriteFile(assPath, []byte(assContent), 0o644); err != nil {
		t.Fatal(err)
	}

	// Create an external font stub to test external font inclusion (copy path).
	// Also create an alternative video cut with matching duration (1s) to verify AltVideos audio extraction.
	altVideo := filepath.Join(tmp, "ep01_anilibria.mkv")
	if out, err := exec.Command(ff, "-y", "-hide_banner", "-v", "error", "-i", filepath.Join(tmp, "ep01.mp4"), "-c", "copy", altVideo).CombinedOutput(); err != nil {
		t.Fatalf("create alt video: %v\n%s", err, string(out))
	}

	// Create a mismatched AltVideo (5s duration -> must be skipped by ±2% duration guard!).
	badAlt := filepath.Join(tmp, "ep01_mismatch.mkv")
	if out, err := exec.Command(ff, "-y", "-hide_banner", "-v", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration=5", "-c:a", "aac", badAlt).CombinedOutput(); err != nil {
		t.Fatalf("create bad alt video: %v\n%s", err, string(out))
	}

	caps := DetectCapabilities(ctx, ff, fp)
	if !caps.HasZscale {
		t.Fatal("expected zscale in local gyan ffmpeg build")
	}

	outDir := filepath.Join(tmp, "compiled")
	res, err := CompileEpisode(ctx, EpisodeSpec{
		SourcePath: srcVideo,
		MediaHint:  "anime",
		Title:      "Test Episode 1",
		OutDir:     outDir,
		Options: Options{
			FFmpegPath:       ff,
			FFprobePath:      fp,
			Encoder:          EncoderLibX264,
			Profile:          ProfileSDR,
			SegmentSec:       2,
			AudioBitrate:     "128k",
			HasZscale:        caps.HasZscale,
			HasWebP:          caps.HasWebP,
			IncludeHLSWebVTT: true,
			ScrubFormat:      "jpeg",
			WriteChecksums:   true,
		},
		Capabilities:  &caps,
		AllowedLadder: []string{"240p"},
		ExternalAudio: []ExternalAudioInput{
			{Path: altVideo, Language: "ru", Label: "Дубляж (AniLibria)", Flags: []string{"dub"}, IsAltVideo: true},
			{Path: badAlt, Language: "ru", Label: "Bad Mismatch Dub", Flags: []string{"dub"}, IsAltVideo: true},
		},
		ExternalSubs: []ExternalSubtitleInput{
			{Path: srtPath, Language: "ru", Label: "Русские (полные)", SubKind: "full"},
			{Path: assPath, Language: "en", Label: "English (Signs)", SubKind: "signs"},
		},
	})
	if err != nil {
		t.Fatalf("CompileEpisode: %v", err)
	}

	m := res.Manifest
	if m.SchemaVersion != 1 || m.Packager != "seans-worker" || m.ContainerFormat != "fmp4" {
		t.Fatalf("unexpected manifest header: %+v", m)
	}
	if m.DurationMs < 900 || m.DurationMs > 1200 {
		t.Errorf("DurationMs=%d want ~1000", m.DurationMs)
	}
	if len(m.Variants) != 1 {
		t.Fatalf("variants=%d want 1", len(m.Variants))
	}
	if m.Variants[0].FPS <= 0 || m.Variants[0].FPS >= 240 {
		t.Errorf("invalid post-probe variant FPS=%v (must be realistic < 240, not raw init.mp4 timescale)", m.Variants[0].FPS)
	}
	if m.Source.FPS <= 0 || m.Source.FPS >= 240 {
		t.Errorf("invalid source FPS=%v", m.Source.FPS)
	}
	if len(m.AudioTracks) != 2 {
		t.Fatalf("audio_tracks=%d want 2 (embedded + matching alt video; mismatched alt must be skipped)", len(m.AudioTracks))
	}
	defaultCount := 0
	for _, at := range m.AudioTracks {
		if at.IsDefault {
			defaultCount++
			if at.Slug != "ru_dub" {
				t.Errorf("expected ru_dub to be default, got %q", at.Slug)
			}
		}
	}
	if defaultCount != 1 {
		t.Errorf("default audio count=%d want 1", defaultCount)
	}
	if len(m.SubtitleTracks) != 2 {
		t.Fatalf("subtitle_tracks=%d want 2", len(m.SubtitleTracks))
	}
	if m.Preview == nil || len(m.Preview.SpriteKeys) != 1 {
		t.Fatalf("unexpected preview: %+v", m.Preview)
	}
	if m.ChecksumsKey == nil || *m.ChecksumsKey != "checksums.sha256" {
		t.Errorf("checksums_key=%v", m.ChecksumsKey)
	}

	// Verify EVERY file listed in manifest.json exists on disk and SHA-256 matches!
	for _, f := range m.Files {
		full := filepath.Join(outDir, filepath.FromSlash(f.Key))
		digest, size, err := HashFileSHA256(full)
		if err != nil {
			t.Errorf("missing manifest file %s: %v", f.Key, err)
			continue
		}
		if size != f.SizeBytes || digest != f.SHA256 {
			t.Errorf("hash/size mismatch for %s: got (%d, %s) want (%d, %s)", f.Key, size, digest, f.SizeBytes, f.SHA256)
		}
	}

	// Verify master.m3u8 parses cleanly and contains real post-probe RESOLUTION and RFC 6381 CODECS.
	masterRaw, err := os.ReadFile(res.MasterPath)
	if err != nil {
		t.Fatalf("read master.m3u8: %v", err)
	}
	masterStr := string(masterRaw)
	for _, want := range []string{
		"#EXT-X-VERSION:7",
		"#EXT-X-INDEPENDENT-SEGMENTS",
		"RESOLUTION=320x180",
		`AUDIO="audio"`,
		`CODECS="avc1.`,
		"mp4a.40.2",
		"CLOSED-CAPTIONS=NONE",
		"v/240p/index.m3u8",
	} {
		if !strings.Contains(masterStr, want) {
			t.Errorf("master.m3u8 missing %q:\n%s", want, masterStr)
		}
	}

	// Verify video & audio fMP4 media playlists parse cleanly with #EXT-X-MAP:URI="init.mp4".
	for _, key := range []string{m.Variants[0].PlaylistKey, m.AudioTracks[0].PlaylistKey} {
		raw, err := os.ReadFile(filepath.Join(outDir, filepath.FromSlash(key)))
		if err != nil {
			t.Fatalf("read playlist %s: %v", key, err)
		}
		pl, err := ParseMediaPlaylist(string(raw))
		if err != nil {
			t.Fatalf("parse playlist %s: %v", key, err)
		}
		if !pl.HasMap || pl.InitURI != "init.mp4" || len(pl.Segments) == 0 || !pl.HasEndlist {
			t.Errorf("invalid fMP4 playlist %s: %+v", key, pl)
		}
	}

	// Verify CP1251 .srt was normalized to valid UTF-8 Cyrillic.
	for _, st := range m.SubtitleTracks {
		if st.SRTKey != nil {
			srtBytes, err := os.ReadFile(filepath.Join(outDir, filepath.FromSlash(*st.SRTKey)))
			if err != nil {
				t.Fatalf("read normalized srt: %v", err)
			}
			if !utf8.Valid(srtBytes) || !strings.Contains(string(srtBytes), "Привет, мир!") {
				t.Errorf("normalized srt invalid UTF-8 or missing Cyrillic text: %q", string(srtBytes))
			}
		}
		if st.HLSPlaylistKey == nil {
			t.Errorf("expected HLSPlaylistKey for %s", st.Slug)
			continue
		}
		seg0 := filepath.Join(outDir, "subs", st.Slug, "seg_00000.vtt")
		vttRaw, err := os.ReadFile(seg0)
		if err != nil {
			t.Fatalf("read %s: %v", seg0, err)
		}
		if !strings.HasPrefix(string(vttRaw), "WEBVTT\nX-TIMESTAMP-MAP=MPEGTS:0,LOCAL=00:00:00.000\n\n") {
			t.Errorf("bad HLS vtt segment header in %s: %q", seg0, string(vttRaw))
		}
	}

	// Verify manifest.json round-trips from disk cleanly.
	diskManifest, err := os.ReadFile(filepath.Join(outDir, "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	var parsed ManifestV1
	if err := json.Unmarshal(diskManifest, &parsed); err != nil || parsed.SchemaVersion != 1 {
		t.Fatalf("manifest.json unmarshal failed: err=%v parsed=%+v", err, parsed)
	}
}

func TestCompileEpisode_RealHEVCIntegration(t *testing.T) {
	ff, fp := requireFFmpeg(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	caps := DetectCapabilities(ctx, ff, fp)
	if !caps.Encoders["libx265"] {
		t.Skip("libx265 not available in ffmpeg")
	}

	tmp := t.TempDir()
	srcVideo := filepath.Join(tmp, "hevc_src.mp4")
	makeSyntheticVideo(t, ff, srcVideo, true)

	outDir := filepath.Join(tmp, "compiled_hevc")
	res, err := CompileEpisode(ctx, EpisodeSpec{
		SourcePath: srcVideo,
		OutDir:     outDir,
		Options: Options{
			FFmpegPath:     ff,
			FFprobePath:    fp,
			Encoder:        EncoderLibX265,
			Profile:        ProfileSDR,
			SegmentSec:     2,
			AudioBitrate:   "128k",
			HEVC:           true,
			HasZscale:      caps.HasZscale,
			ScrubFormat:    "jpeg",
			WriteChecksums: true,
		},
		Capabilities:  &caps,
		AllowedLadder: []string{"240p"},
	})
	if err != nil {
		t.Fatalf("CompileEpisode HEVC: %v", err)
	}
	if len(res.Manifest.Variants) != 1 {
		t.Fatalf("variants=%d want 1", len(res.Manifest.Variants))
	}
	v := res.Manifest.Variants[0]
	if v.Name != "240p" {
		t.Errorf("HEVC-only variant name=%q want 240p", v.Name)
	}
	if !strings.HasPrefix(v.Codecs, "hvc1.1.6.") {
		t.Errorf("HEVC codecs=%q want hvc1.1.6.*", v.Codecs)
	}
	masterBytes, _ := os.ReadFile(res.MasterPath)
	masterStr := string(masterBytes)
	if !strings.Contains(masterStr, `CODECS="hvc1.1.6.`) || !strings.Contains(masterStr, `,mp4a.40.2"`) {
		t.Errorf("HEVC master.m3u8 missing combined codecs:\n%s", masterStr)
	}
}

func TestCompileEpisode_RealAnime10BitAndCancellation(t *testing.T) {
	ff, fp := requireFFmpeg(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	caps := DetectCapabilities(ctx, ff, fp)
	if !caps.HasZscale || !caps.HasDeband {
		t.Skip("zscale or deband filter unavailable in ffmpeg")
	}

	tmp := t.TempDir()
	src10Bit := filepath.Join(tmp, "anime_10bit.mkv")
	args := []string{
		"-y", "-hide_banner", "-v", "error",
		"-f", "lavfi", "-i", "testsrc=size=320x180:rate=24:duration=1",
		"-vf", "setparams=color_primaries=bt709:color_trc=bt709:colorspace=bt709:range=limited,format=yuv420p10le",
		"-c:v", "libx264", "-pix_fmt", "yuv420p10le",
		"-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709", "-color_range", "tv",
		src10Bit,
	}
	if out, err := exec.Command(ff, args...).CombinedOutput(); err != nil {
		t.Fatalf("generate 10-bit anime clip: %v\n%s", err, string(out))
	}

	outDir := filepath.Join(tmp, "compiled_anime")
	res, err := CompileEpisode(ctx, EpisodeSpec{
		SourcePath: src10Bit,
		MediaHint:  "anime",
		OutDir:     outDir,
		Options: Options{
			FFmpegPath:     ff,
			FFprobePath:    fp,
			Encoder:        EncoderLibX264,
			Profile:        ProfileAuto, // must auto-detect anime_10bit
			SegmentSec:     2,
			AudioBitrate:   "128k",
			HasZscale:      caps.HasZscale,
			ScrubFormat:    "jpeg",
			WriteChecksums: true,
		},
		Capabilities:  &caps,
		AllowedLadder: []string{"240p"},
	})
	if err != nil {
		t.Fatalf("CompileEpisode anime 10-bit: %v", err)
	}
	if res.Manifest.Source.PixFmt != "yuv420p10le" {
		t.Errorf("source pix_fmt=%q want yuv420p10le", res.Manifest.Source.PixFmt)
	}
	if len(res.Manifest.Variants) != 1 {
		t.Fatalf("variants=%d want 1", len(res.Manifest.Variants))
	}

	// Verify cancellation aborts CompileEpisode immediately.
	cancelCtx, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	if _, err := CompileEpisode(cancelCtx, EpisodeSpec{
		SourcePath:   src10Bit,
		OutDir:       filepath.Join(tmp, "cancelled"),
		Options:      Options{FFmpegPath: ff, FFprobePath: fp, Encoder: EncoderLibX264, SegmentSec: 2, HasZscale: caps.HasZscale},
		Capabilities: &caps,
	}); err == nil {
		t.Error("expected error for already-cancelled context")
	}
}

func TestSanitizeFontFilename_AsciiSafe(t *testing.T) {
	if got := sanitizeFontFilename("Мой Шрифт.ttf", 0); got != "font_000.ttf" {
		t.Errorf("got %q want font_000.ttf", got)
	}
	if got := sanitizeFontFilename("NotoSans-Bold.TTF", 1); got != "NotoSans-Bold.ttf" {
		t.Errorf("got %q want NotoSans-Bold.ttf", got)
	}
}
