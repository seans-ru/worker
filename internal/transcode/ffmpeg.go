package transcode

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

type Encoder string

const (
	EncoderAuto      Encoder = "auto"
	EncoderLibX264   Encoder = "libx264"
	EncoderNVENCH264 Encoder = "h264_nvenc"
	EncoderQSVH264   Encoder = "h264_qsv"
	EncoderAMFH264   Encoder = "h264_amf"
	EncoderLibX265   Encoder = "libx265"
	EncoderNVENCHEVC Encoder = "hevc_nvenc"
	EncoderQSVHEVC   Encoder = "hevc_qsv"
	EncoderAMFHEVC   Encoder = "hevc_amf"
)

var (
	ErrZscaleRequired     = errors.New("libzimg (zscale) filter is required for HDR-to-SDR and 10-bit anime transcoding")
	ErrUnsupportedEncoder = errors.New("unsupported ffmpeg encoder")
)

// Options configures fMP4 HLS v7 compilation.
type Options struct {
	FFmpegPath       string
	FFprobePath      string
	Encoder          Encoder
	Profile          Profile
	SegmentSec       int
	AudioBitrate     string
	HEVC             bool
	IncludeHEVC      bool
	Keep10BitHEVC    bool
	HasZscale        bool
	HasWebP          bool
	IncludeHLSWebVTT bool
	ScrubFormat      string // "jpeg" (default) | "webp"
	WriteChecksums   bool
	FastRemux        bool
}

func (o Options) withDefaults() Options {
	if o.FFmpegPath == "" {
		o.FFmpegPath = "ffmpeg"
	}
	if o.FFprobePath == "" {
		o.FFprobePath = "ffprobe"
	}
	if o.Encoder == "" {
		o.Encoder = EncoderLibX264
	}
	if o.Profile == "" {
		o.Profile = ProfileSDR
	}
	if o.SegmentSec < 2 || o.SegmentSec > 12 {
		o.SegmentSec = 8
	}
	if o.AudioBitrate == "" {
		o.AudioBitrate = "160k"
	}
	if o.ScrubFormat == "" {
		o.ScrubFormat = "jpeg"
	}
	return o
}

// VideoHLSParams configures a video-only fMP4 HLS v7 transcode invocation.
type VideoHLSParams struct {
	SrcPath          string
	OutDir           string // e.g. "<out>/v/1080p"
	Rung             Rung
	Encoder          Encoder
	Profile          Profile
	CFR              string
	FPSSec           float64
	SegmentSec       int
	Keep10BitHEVC    bool
	HasZscale        bool
	SrcHeight        int
	InColorMatrix    string // optional probed input color_space
	InColorTransfer  string // optional probed input color_transfer
	InColorPrimaries string
	InColorRange     string
}

// VideoHLSArgs builds the FFmpeg argument list for one strictly video-only fMP4 HLS v7 rendition.
func VideoHLSArgs(p VideoHLSParams) ([]string, error) {
	if p.SrcPath == "" || p.OutDir == "" {
		return nil, fmt.Errorf("video HLS requires src and outDir")
	}
	if err := p.Rung.Validate(); err != nil {
		return nil, err
	}
	enc := p.Encoder
	if enc == "" || enc == EncoderAuto {
		if p.Rung.Codec == CodecHEVC {
			enc = EncoderLibX265
		} else {
			enc = EncoderLibX264
		}
	}
	segSec := p.SegmentSec
	if segSec < 2 || segSec > 12 {
		segSec = 8
	}
	prof := p.Profile
	if prof == "" || prof == ProfileAuto {
		prof = ProfileSDR
	}

	// HDR-to-SDR must never silently produce washed-out colors without zscale.
	if prof == ProfileHDRToSDR && !p.HasZscale {
		return nil, ErrZscaleRequired
	}

	keep10Bit := p.Rung.Codec == CodecHEVC && (p.Keep10BitHEVC || strings.HasPrefix(p.Rung.ProfileName(), "main10"))
	pixFmt := pickVideoPixFmt(enc, keep10Bit)
	tag := "avc1"
	if p.Rung.Codec == CodecHEVC {
		tag = "hvc1"
	}

	cfr := p.CFR
	if cfr == "" {
		cfr = "24"
	}
	gop := ComputeGOP(p.FPSSec, segSec)

	vf, err := buildVideoFilterGraph(p, prof, cfr, pixFmt, keep10Bit)
	if err != nil {
		return nil, err
	}

	args := []string{
		"-y", "-hide_banner", "-nostdin",
		"-protocol_whitelist", "file,pipe",
		"-i", p.SrcPath,
		"-map", "0:v:0",
		"-an", "-sn", "-dn",
		"-vf", vf,
		"-fps_mode", "cfr",
		"-video_track_timescale", "90000",
	}

	codecArgs, err := buildVideoEncoderArgs(enc, p.Rung, prof, gop, segSec, pixFmt, tag)
	if err != nil {
		return nil, err
	}
	args = append(args, codecArgs...)

	args = append(args,
		"-colorspace", "bt709",
		"-color_primaries", "bt709",
		"-color_trc", "bt709",
		"-color_range", "tv",
		"-progress", "pipe:1", "-nostats",
		"-f", "hls",
		"-hls_segment_type", "fmp4",
		"-hls_time", strconv.Itoa(segSec),
		"-hls_playlist_type", "vod",
		"-hls_flags", "independent_segments",
		"-hls_fmp4_init_filename", "init.mp4",
		"-hls_segment_filename", p.OutDir+"/seg_%05d.m4s",
		p.OutDir+"/index.m3u8",
	)
	return args, nil
}

func buildVideoFilterGraph(p VideoHLSParams, prof Profile, cfr, pixFmt string, keep10Bit bool) (string, error) {
	switch prof {
	case ProfileHDRToSDR:
		tin := mapZscaleTransfer(p.InColorTransfer, "smpte2084")
		pin := mapZscalePrimaries(p.InColorPrimaries, "bt2020")
		min := mapZscaleMatrix(p.InColorMatrix, "bt2020nc")
		rin := mapZscaleRange(p.InColorRange, "limited")
		return fmt.Sprintf(
			"fps=%s,zscale=w=%d:h=%d:filter=lanczos:tin=%s:pin=%s:min=%s:rin=%s:t=linear:npl=100,format=gbrpf32le,zscale=p=bt709,tonemap=tonemap=mobius:param=0.3:desat=2,zscale=t=bt709:m=709:p=709:r=tv:dither=error_diffusion,format=%s,setsar=1",
			cfr, p.Rung.Width, p.Rung.Height, tin, pin, min, rin, pixFmt,
		), nil

	case ProfileAnime10Bit:
		if keep10Bit {
			if !p.HasZscale {
				return "", ErrZscaleRequired
			}
			min, pin, tin, rin := resolveSDRZscaleInputs(p)
			return fmt.Sprintf(
				"fps=%s,deband=1thr=0.015:2thr=0.015:3thr=0.015:4thr=0.015:range=16:blur=1:coupling=1,zscale=w=%d:h=%d:filter=lanczos:min=%s:pin=%s:tin=%s:rin=%s:m=709:p=709:t=709:r=tv,format=%s,setsar=1",
				cfr, p.Rung.Width, p.Rung.Height, min, pin, tin, rin, pixFmt,
			), nil
		}
		// 10-bit anime -> 8-bit anti-banding pipeline.
		debandThr := "0.015"
		debandRange := 16
		if p.Rung.Height <= 480 {
			debandThr = "0.022"
			debandRange = 20
		}
		deband := fmt.Sprintf("deband=1thr=%[1]s:2thr=%[1]s:3thr=%[1]s:4thr=%[1]s:range=%d:blur=1:coupling=1", debandThr, debandRange)
		if p.HasZscale {
			min, pin, tin, rin := resolveSDRZscaleInputs(p)
			return fmt.Sprintf(
				"fps=%s,%s,zscale=w=%d:h=%d:filter=lanczos:min=%s:pin=%s:tin=%s:rin=%s:m=709:p=709:t=709:r=tv:dither=error_diffusion,format=%s,setsar=1",
				cfr, deband, p.Rung.Width, p.Rung.Height, min, pin, tin, rin, pixFmt,
			), nil
		}
		return fmt.Sprintf(
			"fps=%s,%s,scale=w=%d:h=%d:flags=lanczos+accurate_rnd+full_chroma_int:in_color_matrix=auto:out_color_matrix=bt709:in_range=auto:out_range=tv,format=%s,setsar=1",
			cfr, deband, p.Rung.Width, p.Rung.Height, pixFmt,
		), nil

	default: // ProfileSDR
		if p.HasZscale {
			min, pin, tin, rin := resolveSDRZscaleInputs(p)
			return fmt.Sprintf(
				"fps=%s,zscale=w=%d:h=%d:filter=lanczos:min=%s:pin=%s:tin=%s:rin=%s:m=709:p=709:t=709:r=tv:dither=error_diffusion,format=%s,setsar=1",
				cfr, p.Rung.Width, p.Rung.Height, min, pin, tin, rin, pixFmt,
			), nil
		}
		return fmt.Sprintf(
			"fps=%s,scale=w=%d:h=%d:flags=lanczos+accurate_rnd+full_chroma_int:in_color_matrix=auto:out_color_matrix=bt709:in_range=auto:out_range=tv,format=%s,setsar=1",
			cfr, p.Rung.Width, p.Rung.Height, pixFmt,
		), nil
	}
}

func pickVideoPixFmt(enc Encoder, keep10Bit bool) string {
	switch enc {
	case EncoderQSVH264:
		return "nv12"
	case EncoderNVENCHEVC, EncoderQSVHEVC:
		if keep10Bit {
			return "p010le"
		}
		return "nv12"
	case EncoderAMFHEVC:
		if keep10Bit {
			return "p010le"
		}
		return "yuv420p"
	case EncoderLibX265:
		if keep10Bit {
			return "yuv420p10le"
		}
		return "yuv420p"
	default:
		return "yuv420p"
	}
}

func buildVideoEncoderArgs(enc Encoder, r Rung, prof Profile, gop, segSec int, pixFmt, tag string) ([]string, error) {
	isAnime := prof == ProfileAnime10Bit
	is10BitHEVC := r.Codec == CodecHEVC && (pixFmt == "yuv420p10le" || pixFmt == "p010le")
	forceKF := fmt.Sprintf("expr:gte(t,n_forced*%d)", segSec)

	switch enc {
	case EncoderLibX264:
		args := []string{
			"-c:v", "libx264",
			"-profile:v", r.ProfileName(),
			"-level:v", r.LevelOnly(),
			"-preset", "medium",
			"-b:v", r.AvgRate, "-maxrate", r.MaxRate, "-bufsize", r.BufSize,
			"-g", strconv.Itoa(gop), "-keyint_min", strconv.Itoa(gop),
			"-sc_threshold", "0", "-bf", "3",
		}
		if isAnime {
			args = append(args, "-x264-params", "aq-mode=3:aq-strength=0.9:psy-rd=0.4,0:deblock=-1,-1")
		}
		args = append(args,
			"-force_key_frames", forceKF,
			"-pix_fmt", pixFmt,
			"-tag:v", tag,
		)
		return args, nil

	case EncoderNVENCH264:
		return []string{
			"-c:v", "h264_nvenc",
			"-profile:v", r.ProfileName(),
			"-level:v", r.LevelOnly(),
			"-preset", "p5", "-tune", "hq", "-rc", "vbr", "-multipass", "qres",
			"-b:v", r.AvgRate, "-maxrate", r.MaxRate, "-bufsize", r.BufSize,
			"-spatial-aq", "1", "-temporal-aq", "1", "-aq-strength", "8", "-rc-lookahead", "24",
			"-g", strconv.Itoa(gop), "-no-scenecut", "1", "-forced-idr", "1", "-bf", "3", "-b_ref_mode", "middle",
			"-force_key_frames", forceKF,
			"-pix_fmt", pixFmt,
			"-tag:v", tag,
		}, nil

	case EncoderQSVH264:
		return []string{
			"-c:v", "h264_qsv",
			"-profile:v", r.ProfileName(),
			"-level:v", r.LevelOnly(),
			"-preset", "medium", "-look_ahead", "1",
			"-b:v", r.AvgRate, "-maxrate", r.MaxRate, "-bufsize", r.BufSize,
			"-g", strconv.Itoa(gop), "-forced_idr", "1",
			"-force_key_frames", forceKF,
			"-pix_fmt", pixFmt,
			"-tag:v", tag,
		}, nil

	case EncoderAMFH264:
		return []string{
			"-c:v", "h264_amf",
			"-profile:v", r.ProfileName(),
			"-level:v", r.LevelOnly(),
			"-quality", "quality", "-rc", "vbr_peak",
			"-b:v", r.AvgRate, "-maxrate", r.MaxRate, "-bufsize", r.BufSize,
			"-g", strconv.Itoa(gop), "-header_insertion_mode", "idr", "-aud", "1",
			"-force_key_frames", forceKF,
			"-pix_fmt", pixFmt,
			"-tag:v", tag,
		}, nil

	case EncoderLibX265:
		x265Params := fmt.Sprintf("keyint=%d:min-keyint=%d:scenecut=0:open-gop=0:repeat-headers=1:log-level=error", gop, gop)
		if isAnime {
			x265Params += ":aq-mode=3:aq-strength=0.9"
		}
		return []string{
			"-c:v", "libx265",
			"-profile:v", r.ProfileName(),
			"-level:v", r.LevelOnly(),
			"-preset", "medium",
			"-b:v", r.AvgRate, "-maxrate", r.MaxRate, "-bufsize", r.BufSize,
			"-x265-params", x265Params,
			"-force_key_frames", forceKF,
			"-pix_fmt", pixFmt,
			"-tag:v", tag,
		}, nil

	case EncoderNVENCHEVC:
		return []string{
			"-c:v", "hevc_nvenc",
			"-profile:v", r.ProfileName(),
			"-tier", "main", "-level:v", r.LevelOnly(),
			"-preset", "p5", "-tune", "hq", "-rc", "vbr", "-multipass", "qres",
			"-b:v", r.AvgRate, "-maxrate", r.MaxRate, "-bufsize", r.BufSize,
			"-spatial-aq", "1", "-temporal-aq", "1", "-aq-strength", "8", "-rc-lookahead", "24",
			"-g", strconv.Itoa(gop), "-no-scenecut", "1", "-forced-idr", "1", "-bf", "3", "-b_ref_mode", "middle",
			"-force_key_frames", forceKF,
			"-pix_fmt", pixFmt,
			"-tag:v", tag,
		}, nil

	case EncoderQSVHEVC:
		return []string{
			"-c:v", "hevc_qsv",
			"-profile:v", r.ProfileName(),
			"-level:v", r.LevelOnly(),
			"-preset", "medium", "-look_ahead", "1",
			"-b:v", r.AvgRate, "-maxrate", r.MaxRate, "-bufsize", r.BufSize,
			"-g", strconv.Itoa(gop), "-forced_idr", "1",
			"-force_key_frames", forceKF,
			"-pix_fmt", pixFmt,
			"-tag:v", tag,
		}, nil

	case EncoderAMFHEVC:
		return []string{
			"-c:v", "hevc_amf",
			"-profile:v", r.ProfileName(),
			"-level:v", r.LevelOnly(),
			"-quality", "quality", "-rc", "vbr_peak",
			"-b:v", r.AvgRate, "-maxrate", r.MaxRate, "-bufsize", r.BufSize,
			"-g", strconv.Itoa(gop), "-header_insertion_mode", "idr", "-aud", "1",
			"-force_key_frames", forceKF,
			"-pix_fmt", pixFmt,
			"-tag:v", tag,
		}, nil

	default:
		return nil, fmt.Errorf("%w: %s (10bit=%v)", ErrUnsupportedEncoder, enc, is10BitHEVC)
	}
}

// AudioHLSParams configures an audio-only fMP4 HLS v7 track.
type AudioHLSParams struct {
	SrcPath     string
	OutDir      string // e.g. "<out>/a/ru_dub"
	StreamIndex int    // global ffprobe stream index; if < 0 uses AudioIndex (0:a:N)
	AudioIndex  int
	DurationSec float64
	SegmentSec  int
	Bitrate     string // e.g. 160k
	OffsetMs    int    // positive delays, negative trims
}

// AudioHLSArgs builds the FFmpeg argument list for one audio-only fMP4 HLS v7 rendition.
func AudioHLSArgs(p AudioHLSParams) ([]string, error) {
	if p.SrcPath == "" || p.OutDir == "" {
		return nil, fmt.Errorf("audio HLS requires src and outDir")
	}
	segSec := p.SegmentSec
	if segSec < 2 || segSec > 30 {
		segSec = 12
	}
	bitrate := p.Bitrate
	if bitrate == "" {
		bitrate = "160k"
	}

	mapSpec := fmt.Sprintf("0:%d", p.StreamIndex)
	if p.StreamIndex < 0 {
		ai := p.AudioIndex
		if ai < 0 {
			ai = 0
		}
		mapSpec = fmt.Sprintf("0:a:%d", ai)
	}

	var afParts []string
	if p.OffsetMs > 0 {
		afParts = append(afParts, fmt.Sprintf("adelay=%d:all=1", p.OffsetMs))
		afParts = append(afParts, "aresample=async=1:first_pts=0")
	} else if p.OffsetMs < 0 {
		absSec := float64(-p.OffsetMs) / 1000.0
		afParts = append(afParts, fmt.Sprintf("atrim=start=%.3f", absSec), "asetpts=PTS-STARTPTS", "aresample=async=1:first_pts=0")
	} else {
		afParts = append(afParts, "aresample=async=1:first_pts=0")
	}
	if p.DurationSec > 0 {
		durStr := fmt.Sprintf("%.6f", p.DurationSec)
		afParts = append(afParts, fmt.Sprintf("apad=whole_dur=%s", durStr), fmt.Sprintf("atrim=0:%s", durStr))
	}

	args := []string{
		"-y", "-hide_banner", "-nostdin",
		"-protocol_whitelist", "file,pipe",
		"-i", p.SrcPath,
		"-map", mapSpec,
		"-vn", "-sn", "-dn",
		"-af", strings.Join(afParts, ","),
		"-ac", "2",
		"-ar", "48000",
		"-c:a", "aac",
		"-profile:a", "aac_low",
		"-b:a", bitrate,
		"-video_track_timescale", "90000",
		"-progress", "pipe:1", "-nostats",
		"-f", "hls",
		"-hls_segment_type", "fmp4",
		"-hls_time", strconv.Itoa(segSec),
		"-hls_playlist_type", "vod",
		"-hls_flags", "independent_segments",
		"-hls_fmp4_init_filename", "init.mp4",
		"-hls_segment_filename", p.OutDir + "/seg_%05d.m4s",
		p.OutDir + "/index.m3u8",
	}
	return args, nil
}

// SubtitleExtractArgs builds FFmpeg args to copy/extract an embedded text subtitle stream.
func SubtitleExtractArgs(srcPath string, subStreamIndex int, codecName, outPath string) []string {
	c := "copy"
	outExt := strings.ToLower(strings.TrimPrefix(filepathExt(outPath), "."))
	if strings.EqualFold(codecName, "mov_text") || strings.EqualFold(codecName, "tx3g") || outExt == "srt" && strings.EqualFold(codecName, "mov_text") {
		c = "srt"
	}
	return []string{
		"-y", "-hide_banner", "-nostdin",
		"-protocol_whitelist", "file,pipe",
		"-i", srcPath,
		"-map", fmt.Sprintf("0:s:%d", subStreamIndex),
		"-vn", "-an", "-dn",
		"-c:s", c,
		outPath,
	}
}

// SubtitleWebVTTArgs builds FFmpeg args to convert an ASS/SSA/SRT subtitle file to WebVTT.
func SubtitleWebVTTArgs(inputSubPath, outVTTPath string) []string {
	return []string{
		"-y", "-hide_banner", "-nostdin",
		"-protocol_whitelist", "file,pipe",
		"-i", inputSubPath,
		"-c:s", "webvtt",
		outVTTPath,
	}
}

// FontExtractArgs builds FFmpeg args to extract a single MKV attachment font stream.
// Note: -dump_attachment:N must appear before -i <src>.
func FontExtractArgs(srcPath string, attachmentStreamIndex int, outPath string) []string {
	return []string{
		"-y", "-hide_banner", "-nostdin",
		"-protocol_whitelist", "file,pipe",
		fmt.Sprintf("-dump_attachment:%d", attachmentStreamIndex),
		outPath,
		"-i", srcPath,
	}
}

// ScrubSpriteArgs builds FFmpeg args to produce 5x5 320x180 JPEG or WebP scrub-preview atlases.
func ScrubSpriteArgs(srcPath, outPattern string, intervalSec int, skipStartSec float64, format string) []string {
	if intervalSec < 1 {
		intervalSec = 10
	}
	isWebP := strings.EqualFold(format, "webp")
	codecArgs := []string{"-c:v", "mjpeg", "-q:v", "4"}
	if isWebP {
		codecArgs = []string{"-c:v", "libwebp", "-quality", "72", "-compression_level", "4"}
	}

	var args []string
	args = append(args, "-y", "-hide_banner", "-nostdin", "-protocol_whitelist", "file,pipe")
	if skipStartSec > 0 {
		args = append(args, "-ss", fmt.Sprintf("%.3f", skipStartSec))
	}
	vf := "fps=1/" + strconv.Itoa(intervalSec) + ":start_time=0:round=near,scale=320:180:force_original_aspect_ratio=decrease,pad=320:180:(ow-iw)/2:(oh-ih)/2:black"
	if !isWebP {
		vf += ",format=yuvj420p"
	}
	vf += ",tile=5x5"
	args = append(args,
		"-i", srcPath,
		"-vf", vf,
		"-an", "-sn", "-dn",
		"-fps_mode", "vfr",
	)
	args = append(args, codecArgs...)
	args = append(args, "-start_number", "0", outPattern)
	return args
}

// PosterFrameArgs extracts a single episode preview poster frame as JPEG.
func PosterFrameArgs(srcPath, outPath string, seekSec float64) []string {
	var args []string
	args = append(args, "-y", "-hide_banner", "-nostdin", "-protocol_whitelist", "file,pipe")
	if seekSec > 0 {
		args = append(args, "-ss", fmt.Sprintf("%.3f", seekSec))
	}
	args = append(args,
		"-i", srcPath,
		"-frames:v", "1",
		"-vf", "scale='min(1280,iw)':-2,format=yuvj420p",
		"-an", "-sn", "-dn",
		"-c:v", "mjpeg",
		"-q:v", "3",
		outPath,
	)
	return args
}

// RemuxFaststartArgs builds FFmpeg args for lossless remux with faststart (retained for remux paths).
func RemuxFaststartArgs(srcPath, dstPath string) []string {
	return []string{
		"-y", "-hide_banner", "-nostdin",
		"-protocol_whitelist", "file,pipe",
		"-i", srcPath,
		"-map", "0:v:0",
		"-map", "0:a?",
		"-map_metadata", "0",
		"-c", "copy",
		"-movflags", "+faststart",
		dstPath,
	}
}

func filepathExt(p string) string {
	if idx := strings.LastIndexAny(p, `/\`); idx >= 0 {
		p = p[idx+1:]
	}
	if dot := strings.LastIndexByte(p, '.'); dot >= 0 {
		return p[dot:]
	}
	return ""
}

func resolveSDRZscaleInputs(p VideoHLSParams) (min, pin, tin, rin string) {
	defaultM, defaultP, defaultT := "709", "709", "709"
	if p.SrcHeight > 0 && p.SrcHeight < 720 {
		defaultM, defaultP, defaultT = "170m", "170m", "601"
	}
	min = mapZscaleMatrix(p.InColorMatrix, defaultM)
	pin = mapZscalePrimaries(p.InColorPrimaries, defaultP)
	tin = mapZscaleTransfer(p.InColorTransfer, defaultT)
	rin = mapZscaleRange(p.InColorRange, "limited")
	return
}

func mapZscaleMatrix(ffVal, fallback string) string {
	switch strings.ToLower(strings.TrimSpace(ffVal)) {
	case "bt709":
		return "709"
	case "bt470bg":
		return "470bg"
	case "smpte170m":
		return "170m"
	case "bt2020nc":
		return "bt2020nc"
	case "bt2020c":
		return "bt2020c"
	case "smpte240m":
		return "240m"
	case "fcc":
		return "fcc"
	default:
		return fallback
	}
}

func mapZscalePrimaries(ffVal, fallback string) string {
	switch strings.ToLower(strings.TrimSpace(ffVal)) {
	case "bt709":
		return "709"
	case "bt470bg":
		return "470bg"
	case "smpte170m":
		return "170m"
	case "bt2020":
		return "bt2020"
	case "smpte432":
		return "smpte432"
	default:
		return fallback
	}
}

func mapZscaleTransfer(ffVal, fallback string) string {
	switch strings.ToLower(strings.TrimSpace(ffVal)) {
	case "bt709":
		return "709"
	case "smpte170m":
		return "601"
	case "bt2020-10", "bt2020-12":
		return "2020_10"
	case "smpte2084":
		return "smpte2084"
	case "arib-std-b67":
		return "arib-std-b67"
	case "iec61966-2-1":
		return "iec61966-2-1"
	default:
		return fallback
	}
}

func mapZscaleRange(ffVal, fallback string) string {
	switch strings.ToLower(strings.TrimSpace(ffVal)) {
	case "pc", "full", "jpeg":
		return "full"
	case "tv", "limited", "mpeg":
		return "limited"
	default:
		return fallback
	}
}

// silence math unused import guard if needed
var _ = math.Ceil
