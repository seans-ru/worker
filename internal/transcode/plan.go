package transcode

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Capabilities describes discovered FFmpeg filters and video/audio encoders.
type Capabilities struct {
	FFmpegPath  string
	FFprobePath string
	Filters     map[string]bool
	Encoders    map[string]bool
	HasZscale   bool
	HasTonemap  bool
	HasDeband   bool
	HasWebP     bool
}

// DetectCapabilities inspects the local FFmpeg binary for required filters and encoders.
func DetectCapabilities(ctx context.Context, ffmpegPath, ffprobePath string) Capabilities {
	if ffmpegPath == "" {
		ffmpegPath = "ffmpeg"
	}
	if ffprobePath == "" {
		ffprobePath = "ffprobe"
	}
	caps := Capabilities{
		FFmpegPath:  ffmpegPath,
		FFprobePath: ffprobePath,
		Filters:     map[string]bool{},
		Encoders:    map[string]bool{},
	}

	if out, err := exec.CommandContext(ctx, ffmpegPath, "-hide_banner", "-filters").CombinedOutput(); err == nil {
		parseFFmpegFilterList(string(out), caps.Filters)
	}
	if out, err := exec.CommandContext(ctx, ffmpegPath, "-hide_banner", "-encoders").CombinedOutput(); err == nil {
		parseFFmpegEncoderList(string(out), caps.Encoders)
	}

	caps.HasZscale = caps.Filters["zscale"]
	caps.HasTonemap = caps.Filters["tonemap"]
	caps.HasDeband = caps.Filters["deband"]
	caps.HasWebP = caps.Encoders["libwebp"]
	return caps
}

func parseFFmpegFilterList(out string, dst map[string]bool) {
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) >= 2 && len(fields[0]) <= 6 && strings.ContainsAny(fields[0], "TSC.") {
			dst[fields[1]] = true
		}
	}
}

func parseFFmpegEncoderList(out string, dst map[string]bool) {
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) >= 2 && len(fields[0]) == 6 && strings.ContainsAny(fields[0], "VASF.XBD") {
			dst[fields[1]] = true
		}
	}
}

// CheckEncoderSmoke runs a 1-frame smoke test for GPU encoders so broken drivers fall back cleanly to CPU.
func CheckEncoderSmoke(ctx context.Context, ffmpegPath string, enc Encoder) bool {
	if ffmpegPath == "" {
		ffmpegPath = "ffmpeg"
	}
	var extra []string
	switch enc {
	case EncoderLibX264:
		return true
	case EncoderLibX265:
		return true
	case EncoderNVENCH264:
		extra = []string{"-c:v", "h264_nvenc", "-preset", "p5"}
	case EncoderQSVH264:
		extra = []string{"-c:v", "h264_qsv", "-preset", "medium"}
	case EncoderAMFH264:
		extra = []string{"-c:v", "h264_amf", "-quality", "quality"}
	case EncoderNVENCHEVC:
		extra = []string{"-c:v", "hevc_nvenc", "-preset", "p5"}
	case EncoderQSVHEVC:
		extra = []string{"-c:v", "hevc_qsv", "-preset", "medium"}
	case EncoderAMFHEVC:
		extra = []string{"-c:v", "hevc_amf", "-quality", "quality"}
	default:
		return false
	}

	tCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	pixFmt := "yuv420p"
	if enc == EncoderQSVH264 || enc == EncoderQSVHEVC {
		pixFmt = "nv12"
	}
	args := []string{
		"-v", "error", "-f", "lavfi", "-i", fmt.Sprintf("color=c=black:s=320x240:d=0.1,format=%s", pixFmt),
		"-frames:v", "1",
	}
	args = append(args, extra...)
	args = append(args, "-f", "null", "-")
	return exec.CommandContext(tCtx, ffmpegPath, args...).Run() == nil
}

// ResolveEncoder picks a working encoder for the requested codec, falling back to libx264 / libx265.
func ResolveEncoder(preferred Encoder, codec VideoCodec, caps Capabilities, ctx context.Context) Encoder {
	fallback := EncoderLibX264
	if codec == CodecHEVC {
		fallback = EncoderLibX265
	}
	enc := preferred
	if enc == "" || enc == EncoderAuto {
		return fallback
	}
	if caps.Encoders != nil && len(caps.Encoders) > 0 && !caps.Encoders[string(enc)] {
		return fallback
	}
	if enc != fallback && !CheckEncoderSmoke(ctx, caps.FFmpegPath, enc) {
		return fallback
	}
	return enc
}

// ExternalAudioInput describes an external audio file or alternative video cut to extract audio from.
type ExternalAudioInput struct {
	Path        string
	Language    string
	Label       string
	Flags       []string
	TrackName   string
	StreamIndex int
	OffsetMs    int
	IsAltVideo  bool
}

type ArtworkInput struct {
	Path string
	Role string // poster | cover | fanart | backdrop | season
}

// EpisodeSpec is the complete input specification for CompileEpisode.
type EpisodeSpec struct {
	SourcePath    string
	MediaHint     string // e.g. "anime", "movie"
	Title         string
	OutDir        string
	Options       Options
	Capabilities  *Capabilities // optional pre-detected capabilities
	AllowedLadder []string      // optional rung names from Claim.HLS.Ladder
	ExternalAudio []ExternalAudioInput
	ExternalSubs  []ExternalSubtitleInput
	ExternalFonts []string
	Artwork       []ArtworkInput
	OnProgress    func(CompileProgress)
}

type CompileProgress struct {
	Stage      string // probe | video | audio | subtitles | scrub | post_probe | playlist | manifest
	ItemName   string // e.g. "1080p", "ru_dub"
	StageIndex int
	StageTotal int
	Percent    float64
	FPS        float64
	Speed      string
}

type CompileResult struct {
	OutDir        string
	Manifest      *ManifestV1
	MasterPath    string
	ChecksumsPath string
}

// StageState tracks completed compilation stages for crash-safe resume.
type StageState struct {
	SourcePath     string          `json:"source_path"`
	CompletedVideo map[string]bool `json:"completed_video"`
	CompletedAudio map[string]bool `json:"completed_audio"`
	MasterDone     bool            `json:"master_done"`
	ManifestDone   bool            `json:"manifest_done"`
}

func loadStageState(p, srcPath string) StageState {
	st := StageState{
		SourcePath:     srcPath,
		CompletedVideo: map[string]bool{},
		CompletedAudio: map[string]bool{},
	}
	if p == "" {
		return st
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return st
	}
	var parsed StageState
	if err := json.Unmarshal(data, &parsed); err != nil {
		return st
	}
	if parsed.SourcePath != srcPath {
		return st
	}
	if parsed.CompletedVideo == nil {
		parsed.CompletedVideo = map[string]bool{}
	}
	if parsed.CompletedAudio == nil {
		parsed.CompletedAudio = map[string]bool{}
	}
	return parsed
}

func saveStageState(p string, st StageState) {
	if p == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, p)
}

// CompileEpisode compiles one media source into a complete unified fMP4 HLS v7 asset directory
// with master.m3u8, video/audio fMP4 renditions, subtitles/fonts, 5×5 scrub preview,
// SHA-256 checksums, and schema_version: 1 manifest.json written LAST.
func CompileEpisode(ctx context.Context, spec EpisodeSpec) (*CompileResult, error) {
	if spec.SourcePath == "" || spec.OutDir == "" {
		return nil, fmt.Errorf("CompileEpisode requires SourcePath and OutDir")
	}
	opts := spec.Options.withDefaults()

	var caps Capabilities
	if spec.Capabilities != nil {
		caps = *spec.Capabilities
	} else {
		caps = DetectCapabilities(ctx, opts.FFmpegPath, opts.FFprobePath)
	}
	// Respect explicit HasZscale override if caller did not pre-populate Capabilities.
	if spec.Capabilities == nil && opts.HasZscale {
		caps.HasZscale = true
	}

	emit := func(p CompileProgress) {
		if spec.OnProgress != nil {
			spec.OnProgress(p)
		}
	}

	// 1. Probe input source.
	emit(CompileProgress{Stage: "probe", Percent: 0})
	srcProbe, err := ProbeSource(ctx, opts.FFprobePath, spec.SourcePath)
	if err != nil {
		return nil, fmt.Errorf("probe source: %w", err)
	}
	if srcProbe.DurationSec <= 0 {
		return nil, fmt.Errorf("probe source %s: zero duration", spec.SourcePath)
	}

	profile := ResolveProfile(opts.Profile, *srcProbe, spec.MediaHint)
	if profile == ProfileHDRToSDR && !caps.HasZscale {
		return nil, ErrZscaleRequired
	}

	if err := os.MkdirAll(spec.OutDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir outDir: %w", err)
	}

	// 2. Build and cap ABR video ladder (H.264 base, HEVC-only, or H.264 + optional HEVC top rung).
	baseCodec := CodecH264
	if opts.HEVC && !opts.IncludeHEVC {
		baseCodec = CodecHEVC
	}
	baseLadder := FilterLadderByNames(BaseLadder(baseCodec, profile, false), spec.AllowedLadder)
	rungs := CapLadder(baseLadder, srcProbe.Video.Width, srcProbe.Video.Height, srcProbe.Video.SARNum, srcProbe.Video.SARDen, srcProbe.Video.BitrateBps, srcProbe.Video.FPS)
	if opts.IncludeHEVC && len(rungs) > 0 {
		// Add optional HEVC rung at top available resolution (capped to source).
		hevcBase := CapLadder(BaseLadder(CodecHEVC, profile, false), srcProbe.Video.Width, srcProbe.Video.Height, srcProbe.Video.SARNum, srcProbe.Video.SARDen, srcProbe.Video.BitrateBps, srcProbe.Video.FPS)
		if len(hevcBase) > 0 {
			rungs = append(rungs, hevcBase[len(hevcBase)-1])
		}
	}

	statePath := filepath.Join(spec.OutDir, "stage-state.json")
	stageState := loadStageState(statePath, spec.SourcePath)
	stageTotal := len(rungs) + 6

	// 3. Encode all video renditions (strictly video-only fMP4 HLS v7).
	videoPlaylists := make([]PlaylistVariant, 0, len(rungs))
	manifestVariants := make([]ManifestVariant, 0, len(rungs))

	for idx, rung := range rungs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		varName := rung.VariantName(opts.HEVC)
		vDir := filepath.Join(spec.OutDir, "v", varName)
		enc := ResolveEncoder(opts.Encoder, rung.Codec, caps, ctx)

		emit(CompileProgress{Stage: "video", ItemName: varName, StageIndex: idx + 1, StageTotal: stageTotal})

		needEncode := !stageState.CompletedVideo[varName] || !hasValidPlaylist(filepath.Join(vDir, "index.m3u8"))
		if needEncode {
			if err := os.MkdirAll(vDir, 0o755); err != nil {
				return nil, fmt.Errorf("mkdir v/%s: %w", varName, err)
			}
			args, err := VideoHLSArgs(VideoHLSParams{
				SrcPath:          spec.SourcePath,
				OutDir:           filepath.ToSlash(vDir),
				Rung:             rung,
				Encoder:          enc,
				Profile:          profile,
				CFR:              srcProbe.Video.CFR,
				FPSSec:           srcProbe.Video.FPS,
				SegmentSec:       opts.SegmentSec,
				Keep10BitHEVC:    opts.Keep10BitHEVC,
				HasZscale:        caps.HasZscale,
				SrcHeight:        srcProbe.Video.Height,
				InColorMatrix:    srcProbe.Video.ColorSpace,
				InColorTransfer:  srcProbe.Video.ColorTransfer,
				InColorPrimaries: srcProbe.Video.ColorPrimaries,
				InColorRange:     srcProbe.Video.ColorRange,
			})
			if err != nil {
				return nil, fmt.Errorf("build video args %s: %w", varName, err)
			}
			dur := srcProbe.DurationSec
			err = runFFmpegInDirWithProgress(ctx, opts.FFmpegPath, vDir, args, func(s ProgressSample) {
				pct := 0.0
				if dur > 0 {
					pct = math.Min(100.0, (s.OutTimeSec/dur)*100.0)
				}
				emit(CompileProgress{
					Stage: "video", ItemName: varName, StageIndex: idx + 1, StageTotal: stageTotal,
					Percent: pct, FPS: s.FPS, Speed: s.Speed,
				})
			})
			if err != nil {
				return nil, fmt.Errorf("encode video %s: %w", varName, err)
			}
			stageState.CompletedVideo[varName] = true
			saveStageState(statePath, stageState)
		}
	}

	// 4. Collect & encode all audio tracks (embedded + matching AltVideos ±2% + external).
	audioBitrateBps, err := ParseBitrate(opts.AudioBitrate)
	if err != nil || audioBitrateBps <= 0 {
		audioBitrateBps = 160_000
	}

	var audioJobs []audioJob
	usedAudioSlugs := map[string]int{}
	allocAudioSlug := func(lang string, flags []string, isExternal bool) string {
		l := normalizeSubLang(lang)
		if l == "" {
			l = "und"
		}
		kind := classifyAudioKind(flags, isExternal)
		base := sanitizeSlug(l + "_" + kind)
		if base == "" {
			base = "und_orig"
		}
		if _, ok := usedAudioSlugs[base]; !ok {
			usedAudioSlugs[base] = 1
			return base
		}
		for n := 2; ; n++ {
			cand := sanitizeSlug(fmt.Sprintf("%s_%d", base, n))
			if _, ok := usedAudioSlugs[cand]; !ok {
				usedAudioSlugs[base] = n
				return cand
			}
		}
	}

	// Embedded audio streams from primary video.
	for _, a := range srcProbe.Audio {
		lang := a.Language
		if lang == "" {
			lang = "und"
		}
		flags := inferEmbeddedAudioFlags(a)
		label := a.Title
		if label == "" {
			label = defaultAudioLabel(lang, flags)
		}
		audioJobs = append(audioJobs, audioJob{
			srcPath:   spec.SourcePath,
			streamIdx: a.StreamIndex,
			audioIdx:  a.AudioIndex,
			language:  lang,
			label:     label,
			flags:     flags,
			channels:  a.Channels,
		})
	}

	// External audio + alternative video cuts (accept AltVideos only if duration matches within ±2%).
	for _, ext := range spec.ExternalAudio {
		if ext.Path == "" {
			continue
		}
		extProbe, perr := ProbeSource(ctx, opts.FFprobePath, ext.Path)
		if perr != nil || len(extProbe.Audio) == 0 {
			continue
		}
		if ext.IsAltVideo && srcProbe.DurationSec > 0 && extProbe.DurationSec > 0 {
			diff := math.Abs(extProbe.DurationSec-srcProbe.DurationSec) / srcProbe.DurationSec
			if diff > 0.02 {
				continue // skip mismatched alternative video (>±2% duration drift)
			}
		}
		for _, a := range extProbe.Audio {
			lang := firstNonEmpty(ext.Language, a.Language, "und")
			label := firstNonEmpty(ext.Label, ext.TrackName, a.Title, defaultAudioLabel(lang, ext.Flags))
			flags := ext.Flags
			if len(flags) == 0 {
				flags = inferEmbeddedAudioFlags(a)
			}
			audioJobs = append(audioJobs, audioJob{
				srcPath:   ext.Path,
				streamIdx: a.StreamIndex,
				audioIdx:  a.AudioIndex,
				language:  lang,
				label:     label,
				flags:     flags,
				channels:  a.Channels,
				offsetMs:  ext.OffsetMs,
			})
			break // one audio stream per external/alt entry unless explicitly enumerated
		}
	}

	// Pick exactly one default audio track (priority: dub > voice/one_voice > original > first).
	if len(audioJobs) > 0 {
		defIdx := pickDefaultAudioIndex(audioJobs)
		audioJobs[defIdx].isDefault = true
	}

	audioRenditions := make([]AudioRendition, 0, len(audioJobs))
	manifestAudio := make([]ManifestAudioTrack, 0, len(audioJobs))
	for idx := range audioJobs {
		j := &audioJobs[idx]
		j.slug = allocAudioSlug(j.language, j.flags, j.srcPath != spec.SourcePath)
		aDir := filepath.Join(spec.OutDir, "a", j.slug)
		emit(CompileProgress{Stage: "audio", ItemName: j.slug, StageIndex: len(rungs) + idx + 1, StageTotal: stageTotal})

		needEncode := !stageState.CompletedAudio[j.slug] || !hasValidPlaylist(filepath.Join(aDir, "index.m3u8"))
		if needEncode {
			if err := os.MkdirAll(aDir, 0o755); err != nil {
				return nil, fmt.Errorf("mkdir a/%s: %w", j.slug, err)
			}
			args, err := AudioHLSArgs(AudioHLSParams{
				SrcPath:     j.srcPath,
				OutDir:      filepath.ToSlash(aDir),
				StreamIndex: j.streamIdx,
				AudioIndex:  j.audioIdx,
				DurationSec: srcProbe.DurationSec,
				SegmentSec:  opts.SegmentSec,
				Bitrate:     opts.AudioBitrate,
				OffsetMs:    j.offsetMs,
			})
			if err != nil {
				return nil, fmt.Errorf("build audio args %s: %w", j.slug, err)
			}
			if err := runFFmpegInDirWithProgress(ctx, opts.FFmpegPath, aDir, args, nil); err != nil {
				return nil, fmt.Errorf("encode audio %s: %w", j.slug, err)
			}
			stageState.CompletedAudio[j.slug] = true
			saveStageState(statePath, stageState)
		}
		if _, perr := PackHLSStageByterange(aDir, DefaultPackedChunkBytes); perr != nil {
			return nil, fmt.Errorf("pack byterange a/%s: %w", j.slug, perr)
		}
	}

	// 5. Extract subtitles (UTF-8 normalized + WebVTT + optional HLS WebVTT) and MKV/external fonts.
	emit(CompileProgress{Stage: "subtitles", StageIndex: len(rungs) + len(audioJobs) + 1, StageTotal: stageTotal})
	subTracks, subFonts, err := ExtractSubtitlesAndFonts(
		ctx,
		opts.FFmpegPath,
		spec.SourcePath,
		spec.OutDir,
		srcProbe,
		spec.ExternalSubs,
		spec.ExternalFonts,
		opts.SegmentSec,
		opts.IncludeHLSWebVTT,
	)
	if err != nil {
		return nil, fmt.Errorf("subtitles/fonts: %w", err)
	}

	// 6. Generate 5×5 scrub-preview atlas + thumbnails.vtt + episode poster.jpg.
	emit(CompileProgress{Stage: "scrub", StageIndex: len(rungs) + len(audioJobs) + 2, StageTotal: stageTotal})
	scrubFormat := opts.ScrubFormat
	if strings.EqualFold(scrubFormat, "webp") && !caps.HasWebP {
		scrubFormat = "jpeg"
	}
	previewMeta, err := GenerateScrub(
		ctx,
		opts.FFmpegPath,
		spec.SourcePath,
		filepath.Join(spec.OutDir, "preview"),
		srcProbe.DurationSec,
		scrubFormat,
		true,
	)
	if err != nil {
		return nil, fmt.Errorf("scrub preview: %w", err)
	}

	// Copy artwork files if present into art/.
	var artworkMeta []ManifestArtwork
	if len(spec.Artwork) > 0 {
		artDir := filepath.Join(spec.OutDir, "art")
		if err := os.MkdirAll(artDir, 0o755); err == nil {
			for _, art := range spec.Artwork {
				if art.Path == "" {
					continue
				}
				raw, rerr := os.ReadFile(art.Path)
				if rerr != nil || len(raw) == 0 {
					continue
				}
				base := filepath.Base(art.Path)
				extLower := strings.ToLower(filepath.Ext(base))
				if extLower != ".jpg" && extLower != ".jpeg" && extLower != ".png" && extLower != ".webp" {
					continue
				}
				role := sanitizeSlug(art.Role)
				if role == "" {
					role = "art"
				}
				stem := sanitizeSlug(strings.TrimSuffix(base, filepath.Ext(base)))
				if stem == "" {
					stem = "image"
				}
				dstName := role + "_" + stem + extLower
				if err := os.WriteFile(filepath.Join(artDir, dstName), raw, 0o644); err == nil {
					artworkMeta = append(artworkMeta, ManifestArtwork{
						Role:      art.Role,
						Key:       "art/" + dstName,
						SizeBytes: int64(len(raw)),
					})
				}
			}
		}
	}

	// 7. Post-probe all compiled init.mp4 files to obtain real RESOLUTION, CODECS, FRAME-RATE, and BANDWIDTH.
	emit(CompileProgress{Stage: "post_probe", StageIndex: stageTotal - 2, StageTotal: stageTotal})

	// Compute effective audio bitrate for master.m3u8 BANDWIDTH calculation.
	effectiveAudioBps := int64(0)
	for _, j := range audioJobs {
		aDir := filepath.Join(spec.OutDir, "a", j.slug)
		pl, _ := readMediaPlaylist(filepath.Join(aDir, "index.m3u8"))
		initProbe, _ := ProbeInitSegment(ctx, opts.FFprobePath, filepath.Join(aDir, "init.mp4"))
		channels := j.channels
		if initProbe != nil && initProbe.Channels > 0 {
			channels = initProbe.Channels
		}
		if channels <= 0 {
			channels = 2
		}
		audioCodecs := "mp4a.40.2"
		if initProbe != nil {
			audioCodecs = initProbe.AudioCodecString()
		}
		_, _, segCount, totalBytes := ComputeVariantBandwidths(aDir, pl, srcProbe.DurationSec, 0, audioBitrateBps, audioBitrateBps)
		actualABps := audioBitrateBps
		if totalBytes > 0 && srcProbe.DurationSec > 0 {
			measured := int64(math.Round(float64(totalBytes*8) / srcProbe.DurationSec))
			if measured > 0 {
				actualABps = measured
			}
		}
		if j.isDefault || effectiveAudioBps == 0 {
			effectiveAudioBps = actualABps
		}

		audioRenditions = append(audioRenditions, AudioRendition{
			Slug:      j.slug,
			Name:      j.label,
			Language:  normalizeSubLang(j.language),
			Channels:  channels,
			Codecs:    audioCodecs,
			Bitrate:   actualABps,
			IsDefault: j.isDefault,
			URI:       fmt.Sprintf("a/%s/index.m3u8", j.slug),
		})
		flags := j.flags
		if flags == nil {
			flags = []string{}
		}
		manifestAudio = append(manifestAudio, ManifestAudioTrack{
			Slug:           j.slug,
			Language:       normalizeSubLang(j.language),
			Label:          j.label,
			Flags:          flags,
			Codec:          "aac",
			Codecs:         audioCodecs,
			Channels:       channels,
			BitrateBps:     actualABps,
			IsDefault:      j.isDefault,
			PlaylistKey:    fmt.Sprintf("a/%s/index.m3u8", j.slug),
			InitKey:        fmt.Sprintf("a/%s/init.mp4", j.slug),
			SegmentCount:   segCount,
			TotalSizeBytes: totalBytes,
		})
	}

	for _, rung := range rungs {
		varName := rung.VariantName(opts.HEVC)
		vDir := filepath.Join(spec.OutDir, "v", varName)
		pl, err := readMediaPlaylist(filepath.Join(vDir, "index.m3u8"))
		if err != nil {
			return nil, fmt.Errorf("read video playlist %s: %w", varName, err)
		}
		initProbe, err := ProbeInitSegment(ctx, opts.FFprobePath, filepath.Join(vDir, "init.mp4"))
		if err != nil {
			return nil, fmt.Errorf("probe init.mp4 %s: %w", varName, err)
		}
		if _, perr := PackHLSStageByterange(vDir, DefaultPackedChunkBytes); perr != nil {
			return nil, fmt.Errorf("pack byterange v/%s: %w", varName, perr)
		}
		pl, err = readMediaPlaylist(filepath.Join(vDir, "index.m3u8"))
		if err != nil {
			return nil, fmt.Errorf("re-read packed video playlist %s: %w", varName, err)
		}

		width := initProbe.Width
		height := initProbe.Height
		if width <= 0 || height <= 0 {
			width, height = rung.Width, rung.Height
		}
		fps := initProbe.FPS
		if fps <= 0 || fps >= 240 {
			fps = srcProbe.Video.FPS
		}
		if fps <= 0 || fps >= 240 {
			fps = 24.0
		}
		codecs := initProbe.CodecString()
		peakBps, avgBps, segCount, totalBytes := ComputeVariantBandwidths(vDir, pl, srcProbe.DurationSec, effectiveAudioBps, rung.MaxRateBps, rung.AvgRateBps)

		videoPlaylists = append(videoPlaylists, PlaylistVariant{
			Name:             varName,
			URI:              fmt.Sprintf("v/%s/index.m3u8", varName),
			Width:            width,
			Height:           height,
			BandwidthBps:     peakBps,
			AverageBandwidth: avgBps,
			Codecs:           codecs,
			FPS:              fps,
		})
		manifestVariants = append(manifestVariants, ManifestVariant{
			Name:             varName,
			Width:            width,
			Height:           height,
			Bandwidth:        peakBps,
			AverageBandwidth: avgBps,
			Codecs:           codecs,
			FPS:              fps,
			PlaylistKey:      fmt.Sprintf("v/%s/index.m3u8", varName),
			InitKey:          fmt.Sprintf("v/%s/init.mp4", varName),
			SegmentCount:     segCount,
			TotalSizeBytes:   totalBytes,
		})
	}

	// Sort manifest variants by BANDWIDTH ascending to stay strictly aligned with master.m3u8.
	sort.SliceStable(manifestVariants, func(i, j int) bool {
		if manifestVariants[i].Bandwidth != manifestVariants[j].Bandwidth {
			return manifestVariants[i].Bandwidth < manifestVariants[j].Bandwidth
		}
		return manifestVariants[i].Name < manifestVariants[j].Name
	})

	// 8. Render and write master.m3u8.
	emit(CompileProgress{Stage: "playlist", StageIndex: stageTotal - 1, StageTotal: stageTotal})
	subRenditions := make([]SubtitleRendition, 0, len(subTracks))
	for _, st := range subTracks {
		uri := ""
		if st.HLSPlaylistKey != nil && *st.HLSPlaylistKey != "" {
			uri = *st.HLSPlaylistKey
		}
		subRenditions = append(subRenditions, SubtitleRendition{
			Slug:      st.Slug,
			Name:      st.Label,
			Language:  st.Language,
			IsDefault: st.IsDefault,
			IsForced:  st.IsForced,
			URI:       uri,
		})
	}
	masterContent := RenderMasterPlaylist(MasterPlaylist{
		Variants:  videoPlaylists,
		Audio:     audioRenditions,
		Subtitles: subRenditions,
	})
	masterPath := filepath.Join(spec.OutDir, "master.m3u8")
	if err := os.WriteFile(masterPath, []byte(masterContent), 0o644); err != nil {
		return nil, fmt.Errorf("write master.m3u8: %w", err)
	}

	// Remove internal resume stage-state.json before hashing so it is never uploaded as an asset file.
	_ = os.Remove(statePath)

	// 9. Compute SHA-256 of every uploaded file, write checksums.sha256, and write manifest.json LAST.
	emit(CompileProgress{Stage: "manifest", StageIndex: stageTotal, StageTotal: stageTotal})
	manifest := &ManifestV1{
		SchemaVersion:      ManifestSchemaVersion,
		Packager:           "seans-worker",
		CreatedAt:          time.Now().UTC().Format(time.RFC3339),
		ContainerFormat:    "fmp4",
		DurationMs:         srcProbe.DurationMs,
		SegmentDurationSec: float64(opts.SegmentSec),
		MasterKey:          "master.m3u8",
		Source: ManifestSource{
			Filename:   srcProbe.Filename,
			SizeBytes:  srcProbe.SizeBytes,
			VideoCodec: srcProbe.Video.CodecName,
			PixFmt:     srcProbe.Video.PixFmt,
			Width:      srcProbe.Video.Width,
			Height:     srcProbe.Video.Height,
			FPS:        srcProbe.Video.FPS,
			HDRKind:    srcProbe.Video.HDRKind,
		},
		Variants:       manifestVariants,
		AudioTracks:    manifestAudio,
		SubtitleTracks: subTracks,
		SubtitleFonts:  subFonts,
		Preview:        previewMeta,
		Artwork:        artworkMeta,
	}

	if _, err := BuildAndWriteManifest(spec.OutDir, manifest, opts.WriteChecksums); err != nil {
		return nil, fmt.Errorf("write manifest: %w", err)
	}

	res := &CompileResult{
		OutDir:     spec.OutDir,
		Manifest:   manifest,
		MasterPath: masterPath,
	}
	if opts.WriteChecksums {
		res.ChecksumsPath = filepath.Join(spec.OutDir, "checksums.sha256")
	}
	return res, nil
}

func readMediaPlaylist(path string) (*MediaPlaylistInfo, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseMediaPlaylist(string(data))
}

func hasValidPlaylist(path string) bool {
	pl, err := readMediaPlaylist(path)
	return err == nil && pl.HasEndlist && len(pl.Segments) > 0
}

func classifyAudioKind(flags []string, isExternal bool) string {
	for _, f := range flags {
		switch strings.ToLower(f) {
		case "dub", "studio_dub":
			return "dub"
		case "voice", "vo":
			return "vo"
		case "one_voice", "onevoice":
			return "onevoice"
		case "commentary", "comment":
			return "comment"
		case "original", "orig":
			return "orig"
		}
	}
	if isExternal {
		return "ext"
	}
	return "orig"
}

func inferEmbeddedAudioFlags(a AudioStreamInfo) []string {
	t := strings.ToLower(a.Title)
	switch {
	case strings.Contains(t, "дубляж") || strings.Contains(t, "dub") || strings.Contains(t, "anilibria") || strings.Contains(t, "anidub"):
		return []string{"dub"}
	case strings.Contains(t, "многоголос") || strings.Contains(t, "vo") || strings.Contains(t, "voice"):
		return []string{"voice"}
	case strings.Contains(t, "одноголос"):
		return []string{"one_voice"}
	case strings.Contains(t, "comment"):
		return []string{"comment"}
	case strings.Contains(t, "orig") || strings.Contains(t, "оригинал"):
		return []string{"original"}
	}
	return []string{"original"}
}

func defaultAudioLabel(lang string, flags []string) string {
	l := strings.ToLower(lang)
	kind := classifyAudioKind(flags, false)
	switch {
	case l == "ru" && kind == "dub":
		return "Русский (Дубляж)"
	case l == "ru" && kind == "vo":
		return "Русский (Многоголосый)"
	case l == "ru" && kind == "onevoice":
		return "Русский (Одноголосый)"
	case l == "ja":
		return "Оригинал (JA)"
	case l == "en":
		return "English (Original)"
	case l == "ru":
		return "Русский"
	default:
		return strings.ToUpper(lang) + " Audio"
	}
}

type audioJob struct {
	slug      string
	srcPath   string
	streamIdx int
	audioIdx  int
	language  string
	label     string
	flags     []string
	channels  int
	offsetMs  int
	isDefault bool
}

func pickDefaultAudioIndex(jobs []audioJob) int {
	if len(jobs) == 0 {
		return -1
	}
	prio := func(flags []string) int {
		for _, f := range flags {
			switch strings.ToLower(f) {
			case "dub", "studio_dub":
				return 4
			case "voice", "vo", "one_voice", "onevoice":
				return 3
			case "original", "orig":
				return 2
			}
		}
		return 1
	}
	bestIdx := 0
	bestPrio := prio(jobs[0].flags)
	for i := 1; i < len(jobs); i++ {
		if p := prio(jobs[i].flags); p > bestPrio {
			bestIdx = i
			bestPrio = p
		}
	}
	return bestIdx
}
