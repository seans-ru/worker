package transcode

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestVideoHLSArgs_AllEncodersAndProfiles(t *testing.T) {
	rung1080 := BaseLadder(CodecH264, ProfileSDR, false)[3]
	rung480 := BaseLadder(CodecH264, ProfileSDR, false)[1]
	rung1080.Width, rung1080.Height = 1920, 1080
	rung480.Width, rung480.Height = 854, 480

	encoders := []struct {
		enc      Encoder
		codec    VideoCodec
		wantTag  string
		wantPix  string
		wantFlag string
	}{
		{EncoderLibX264, CodecH264, "avc1", "yuv420p", "-c:v,libx264"},
		{EncoderNVENCH264, CodecH264, "avc1", "yuv420p", "-c:v,h264_nvenc"},
		{EncoderQSVH264, CodecH264, "avc1", "nv12", "-c:v,h264_qsv"},
		{EncoderAMFH264, CodecH264, "avc1", "yuv420p", "-c:v,h264_amf"},
		{EncoderLibX265, CodecHEVC, "hvc1", "yuv420p", "-c:v,libx265"},
		{EncoderNVENCHEVC, CodecHEVC, "hvc1", "nv12", "-c:v,hevc_nvenc"},
		{EncoderQSVHEVC, CodecHEVC, "hvc1", "nv12", "-c:v,hevc_qsv"},
		{EncoderAMFHEVC, CodecHEVC, "hvc1", "yuv420p", "-c:v,hevc_amf"},
	}

	for _, tc := range encoders {
		r := rung1080
		if tc.codec == CodecHEVC {
			r = BaseLadder(CodecHEVC, ProfileSDR, false)[3]
			r.Width, r.Height = 1920, 1080
		}
		args, err := VideoHLSArgs(VideoHLSParams{
			SrcPath:    "in.mkv",
			OutDir:     "/out/v/1080p",
			Rung:       r,
			Encoder:    tc.enc,
			Profile:    ProfileSDR,
			CFR:        "24000/1001",
			FPSSec:     23.976,
			SegmentSec: 4,
			HasZscale:  true,
		})
		if err != nil {
			t.Fatalf("%s: unexpected error: %v", tc.enc, err)
		}
		joined := strings.Join(args, ",")
		for _, must := range []string{
			"-map,0:v:0",
			"-an,-sn,-dn",
			"-fps_mode,cfr",
			"-video_track_timescale,90000",
			"-progress,pipe:1,-nostats",
			"-f,hls",
			"-hls_segment_type,fmp4",
			"-hls_fmp4_init_filename,init.mp4",
			"seg_%05d.m4s",
			"index.m3u8",
			"-force_key_frames,expr:gte(t,n_forced*4)",
			"-tag:v," + tc.wantTag,
			tc.wantFlag,
		} {
			if !strings.Contains(joined, must) {
				t.Errorf("%s missing %q in args: %v", tc.enc, must, args)
			}
		}
		// Check -pix_fmt matches expected.
		idx := slices.Index(args, "-pix_fmt")
		if idx < 0 || idx+1 >= len(args) || args[idx+1] != tc.wantPix {
			t.Errorf("%s pix_fmt mismatch: got %v want %s", tc.enc, args, tc.wantPix)
		}
	}

	// HDR10 -> SDR requires zscale and uses tonemap=mobius.
	if _, err := VideoHLSArgs(VideoHLSParams{
		SrcPath: "hdr.mkv", OutDir: "/out/v/1080p", Rung: rung1080, Encoder: EncoderLibX264,
		Profile: ProfileHDRToSDR, CFR: "24", FPSSec: 24, SegmentSec: 4, HasZscale: false,
	}); !errors.Is(err, ErrZscaleRequired) {
		t.Fatalf("expected ErrZscaleRequired, got %v", err)
	}

	hdrArgs, err := VideoHLSArgs(VideoHLSParams{
		SrcPath: "hdr.mkv", OutDir: "/out/v/1080p", Rung: rung1080, Encoder: EncoderNVENCH264,
		Profile: ProfileHDRToSDR, CFR: "24", FPSSec: 24, SegmentSec: 4, HasZscale: true,
	})
	if err != nil {
		t.Fatalf("HDR args: %v", err)
	}
	if !strings.Contains(strings.Join(hdrArgs, " "), "tin=smpte2084") || !strings.Contains(strings.Join(hdrArgs, " "), "tonemap=tonemap=mobius:param=0.3:desat=2") {
		t.Errorf("HDR filtergraph missing zscale+tonemap=mobius: %v", hdrArgs)
	}

	// Anime 10-bit uses deband + dither=error_diffusion + coupling=1 + libx264 aq-mode=3.
	aniArgs, err := VideoHLSArgs(VideoHLSParams{
		SrcPath: "anime.mkv", OutDir: "/out/v/480p", Rung: rung480, Encoder: EncoderLibX264,
		Profile: ProfileAnime10Bit, CFR: "24", FPSSec: 24, SegmentSec: 4, HasZscale: true,
	})
	if err != nil {
		t.Fatalf("Anime args: %v", err)
	}
	aniStr := strings.Join(aniArgs, " ")
	for _, want := range []string{"deband=1thr=0.022", "coupling=1", "dither=error_diffusion", "aq-mode=3", "format=yuv420p"} {
		if !strings.Contains(aniStr, want) {
			t.Errorf("anime args missing %q: %v", want, aniArgs)
		}
	}
}

func TestAudioHLSArgs_OffsetsAndPadding(t *testing.T) {
	pos, err := AudioHLSArgs(AudioHLSParams{
		SrcPath: "dub.flac", OutDir: "/out/a/ru_dub", StreamIndex: 0, DurationSec: 1421.482, SegmentSec: 4, Bitrate: "160k", OffsetMs: 350,
	})
	if err != nil {
		t.Fatalf("AudioHLSArgs +offset: %v", err)
	}
	s := strings.Join(pos, " ")
	for _, want := range []string{
		"-vn -sn -dn",
		"adelay=350:all=1",
		"aresample=async=1:first_pts=0",
		"apad=whole_dur=1421.482000,atrim=0:1421.482000",
		"-ac 2 -ar 48000 -c:a aac -profile:a aac_low -b:a 160k",
		"-video_track_timescale 90000",
		"-hls_segment_type fmp4",
		"-hls_fmp4_init_filename init.mp4",
		"a/ru_dub/seg_%05d.m4s",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("positive offset args missing %q: %v", want, pos)
		}
	}

	neg, err := AudioHLSArgs(AudioHLSParams{
		SrcPath: "dub.ac3", OutDir: "/out/a/ru_vo", StreamIndex: 1, DurationSec: 100, SegmentSec: 4, Bitrate: "128k", OffsetMs: -500,
	})
	if err != nil {
		t.Fatalf("AudioHLSArgs -offset: %v", err)
	}
	ns := strings.Join(neg, " ")
	if !strings.Contains(ns, "atrim=start=0.500,asetpts=PTS-STARTPTS") {
		t.Errorf("negative offset args missing atrim=start: %v", neg)
	}
}

func TestSubtitleAndScrubBuilders(t *testing.T) {
	sub := SubtitleExtractArgs("in.mkv", 2, "mov_text", "/out/subs/en_full/subtitles.srt")
	if !strings.Contains(strings.Join(sub, " "), "-c:s srt") {
		t.Errorf("mov_text must convert to srt, got %v", sub)
	}
	subASS := SubtitleExtractArgs("in.mkv", 0, "ass", "/out/subs/ru_full/subtitles.ass")
	if !strings.Contains(strings.Join(subASS, " "), "-c:s copy") {
		t.Errorf("ass must copy losslessly, got %v", subASS)
	}

	font := FontExtractArgs("in.mkv", 5, "/out/subs/fonts/Noto.ttf")
	dumpIdx := slices.Index(font, "-dump_attachment:5")
	inIdx := slices.Index(font, "-i")
	if dumpIdx < 0 || inIdx < 0 || dumpIdx > inIdx {
		t.Errorf("-dump_attachment must precede -i: %v", font)
	}

	scrubJpg := ScrubSpriteArgs("in.mkv", "/out/preview/sprite_%03d.jpg", 10, 2, "jpeg")
	if !strings.Contains(strings.Join(scrubJpg, " "), "-ss 2.000") || !strings.Contains(strings.Join(scrubJpg, " "), "-c:v mjpeg") {
		t.Errorf("unexpected scrub jpg args: %v", scrubJpg)
	}
	scrubShort := ScrubSpriteArgs("short.mp4", "/out/preview/sprite_%03d.jpg", 1, 0, "jpeg")
	if strings.Contains(strings.Join(scrubShort, " "), "-ss") {
		t.Errorf("short video (skip=0) must not pass -ss: %v", scrubShort)
	}
}
