package transcode

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"math/bits"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// SourceProbe contains complete ffprobe metadata for an input media file.
type SourceProbe struct {
	Path        string
	Filename    string
	SizeBytes   int64
	FormatName  string
	DurationSec float64
	DurationMs  int64
	BitrateBps  int64

	Video       VideoStreamInfo
	Audio       []AudioStreamInfo
	Subtitles   []SubtitleStreamInfo
	Attachments []AttachmentInfo
	Chapters    []ChapterInfo
}

type VideoStreamInfo struct {
	StreamIndex    int
	CodecName      string
	CodecTag       string
	Profile        string
	Level          int
	PixFmt         string
	Width          int
	Height         int
	SARNum         int
	SARDen         int
	DAR            float64
	RFrameRate     string
	AvgFrameRate   string
	FPS            float64
	IsVFR          bool
	CFR            string
	ColorSpace     string
	ColorTransfer  string
	ColorPrimaries string
	ColorRange     string
	IsHDR          bool
	HDRKind        string // sdr | hdr10 | hlg
	Is10Bit        bool
	BitrateBps     int64
	DurationSec    float64
	FrameCount     int64
}

type AudioStreamInfo struct {
	StreamIndex   int // global stream index in container (for -map 0:N)
	AudioIndex    int // 0-based index among audio streams (for -map 0:a:N)
	CodecName     string
	Channels      int
	ChannelLayout string
	SampleRate    int
	BitrateBps    int64
	Language      string
	Title         string
	IsDefault     bool
	IsForced      bool
	DurationSec   float64
}

type SubtitleStreamInfo struct {
	StreamIndex   int
	SubtitleIndex int
	CodecName     string
	Language      string
	Title         string
	IsDefault     bool
	IsForced      bool
	IsBitmap      bool
}

type AttachmentInfo struct {
	StreamIndex int
	Filename    string
	MimeType    string
	IsFont      bool
}

type ChapterInfo struct {
	StartSec float64
	EndSec   float64
	Title    string
}

// InitProbeResult holds post-encode ffprobe results for an fMP4 init.mp4 segment.
type InitProbeResult struct {
	CodecName      string
	CodecTag       string
	Profile        string
	Level          int
	Width          int
	Height         int
	FPS            float64
	PixFmt         string
	Channels       int
	SampleRate     int
	ColorSpace     string
	ColorTransfer  string
	ColorPrimaries string

	// Optional raw ISO BMFF codec configuration fields parsed from avcC / hvcC boxes.
	hasAVCC bool
	avcProf byte
	avcComp byte
	avcLvl  byte

	hasHVCC    bool
	hvcProfSpc byte
	hvcProfIDC byte
	hvcCompat  uint32
	hvcTier    byte
	hvcLvlIDC  byte
	hvcConstr  [6]byte
}

// ProbeSource inspects a media file using ffprobe (full format/streams/chapters + VFR packet interval).
func ProbeSource(ctx context.Context, ffprobePath, srcPath string) (*SourceProbe, error) {
	if ffprobePath == "" {
		ffprobePath = "ffprobe"
	}
	fullOut, err := exec.CommandContext(ctx, ffprobePath, ProbeArgs(srcPath)...).Output()
	if err != nil {
		return nil, fmt.Errorf("ffprobe %s: %w", srcPath, err)
	}

	// Best-effort VFR packet probe over the first 25 seconds.
	var pktOut []byte
	if out, perr := exec.CommandContext(ctx, ffprobePath, ProbePacketsArgs(srcPath)...).Output(); perr == nil {
		pktOut = out
	}

	var sizeBytes int64
	if info, serr := os.Stat(srcPath); serr == nil {
		sizeBytes = info.Size()
	}

	probe, err := ParseSourceProbe(fullOut, pktOut, filepath.Base(srcPath), sizeBytes)
	if err != nil {
		return nil, err
	}
	probe.Path = srcPath
	return probe, nil
}

// ProbeInitSegment probes a compiled fMP4 init.mp4 segment and extracts exact RFC 6381 codec details.
func ProbeInitSegment(ctx context.Context, ffprobePath, initPath string) (*InitProbeResult, error) {
	if ffprobePath == "" {
		ffprobePath = "ffprobe"
	}
	out, err := exec.CommandContext(ctx, ffprobePath, ProbeInitArgs(initPath)...).Output()
	if err != nil {
		return nil, fmt.Errorf("ffprobe init %s: %w", initPath, err)
	}
	res, err := ParseInitProbe(out)
	if err != nil {
		return nil, err
	}

	// Parse raw avcC / hvcC boxes directly from init.mp4 when present for bit-exact RFC 6381 strings.
	if raw, rerr := os.ReadFile(initPath); rerr == nil {
		if res.CodecName == "h264" || res.CodecName == "" {
			parseAVCCFromMP4(raw, res)
		}
		if res.CodecName == "hevc" || res.CodecName == "" {
			parseHVCCFromMP4(raw, res)
		}
	}

	// For H.264 fMP4 init.mp4 alone, ffprobe reports level=-99, omits profile/fps,
	// and often emits the raw movie timescale (e.g. r_frame_rate="12288/1") instead of real FPS.
	// Probe concat:init.mp4|seg_00000.m4s if available so level/profile/fps are exact.
	if res.Level <= 0 || res.Profile == "" || res.PixFmt == "" || res.FPS <= 0 || res.FPS >= 240 {
		seg0 := filepath.Join(filepath.Dir(initPath), "seg_00000.m4s")
		if _, serr := os.Stat(seg0); serr == nil {
			concatSpec := "concat:" + initPath + "|" + seg0
			if cout, cerr := exec.CommandContext(ctx, ffprobePath, ProbeInitArgs(concatSpec)...).Output(); cerr == nil {
				if cRes, cerr2 := ParseInitProbe(cout); cerr2 == nil {
					if res.Profile == "" {
						res.Profile = cRes.Profile
					}
					if res.Level <= 0 && cRes.Level > 0 {
						res.Level = cRes.Level
					}
					if (res.FPS <= 0 || res.FPS >= 240) && cRes.FPS > 0 && cRes.FPS < 240 {
						res.FPS = cRes.FPS
					}
					if res.PixFmt == "" {
						res.PixFmt = cRes.PixFmt
					}
					if res.Width == 0 {
						res.Width = cRes.Width
					}
					if res.Height == 0 {
						res.Height = cRes.Height
					}
					if res.Channels == 0 {
						res.Channels = cRes.Channels
					}
					if res.SampleRate == 0 {
						res.SampleRate = cRes.SampleRate
					}
					if res.CodecName == "" {
						res.CodecName = cRes.CodecName
					}
					if res.CodecTag == "" {
						res.CodecTag = cRes.CodecTag
					}
					if res.ColorSpace == "" {
						res.ColorSpace = cRes.ColorSpace
					}
					if res.ColorTransfer == "" {
						res.ColorTransfer = cRes.ColorTransfer
					}
					if res.ColorPrimaries == "" {
						res.ColorPrimaries = cRes.ColorPrimaries
					}
				}
			}
		}
	}

	return res, nil
}

// AVCCodecString builds the RFC 6381 H.264 codec string (e.g. "avc1.640029", "avc1.64001f").
func (p *InitProbeResult) AVCCodecString() string {
	if p == nil {
		return "avc1.640028"
	}
	if p.hasAVCC {
		return fmt.Sprintf("avc1.%02x%02x%02x", p.avcProf, p.avcComp, p.avcLvl)
	}
	profLower := strings.ToLower(p.Profile)
	var profIDC, compat byte
	switch {
	case strings.Contains(profLower, "high 10"):
		profIDC, compat = 0x6e, 0x00
	case strings.Contains(profLower, "high 4:2:2"):
		profIDC, compat = 0x7a, 0x00
	case strings.Contains(profLower, "high 4:4:4"):
		profIDC, compat = 0xf4, 0x00
	case strings.Contains(profLower, "high"):
		profIDC, compat = 0x64, 0x00
	case strings.Contains(profLower, "main"):
		profIDC, compat = 0x4d, 0x40
	case strings.Contains(profLower, "constrained baseline"):
		profIDC, compat = 0x42, 0xe0
	case strings.Contains(profLower, "baseline"):
		profIDC, compat = 0x42, 0xc0
	default:
		profIDC, compat = 0x64, 0x00
	}

	levelIDC := p.Level
	if levelIDC <= 0 {
		levelIDC = 40 // High@4.0 fallback
	}
	return fmt.Sprintf("avc1.%02x%02x%02x", profIDC, compat, byte(levelIDC))
}

// HVCCodecString builds the RFC 6381 / ISO 14496-15 E.3 HEVC codec string (e.g. "hvc1.1.6.L123.b0").
func (p *InitProbeResult) HVCCodecString() string {
	if p == nil {
		return "hvc1.1.6.L123.b0"
	}
	if p.hasHVCC {
		spc := ""
		switch p.hvcProfSpc {
		case 1:
			spc = "A"
		case 2:
			spc = "B"
		case 3:
			spc = "C"
		}
		tier := "L"
		if p.hvcTier&0x20 != 0 {
			tier = "H"
		}
		// ISO/IEC 14496-15 §8.3.3.1.2 + Annex E.3: general_profile_compatibility_flags is MSB-first (bit 31 = profile 0).
		compatHex := strings.ToUpper(strconv.FormatUint(uint64(bits.Reverse32(p.hvcCompat)), 16))
		if compatHex == "" {
			compatHex = "0"
		}
		// Format 6-byte constraint indicator omitting trailing zero bytes.
		end := 6
		for end > 0 && p.hvcConstr[end-1] == 0 {
			end--
		}
		var constrParts []string
		for i := 0; i < end; i++ {
			constrParts = append(constrParts, fmt.Sprintf("%X", p.hvcConstr[i]))
		}
		constrStr := strings.Join(constrParts, ".")
		if constrStr == "" {
			return fmt.Sprintf("hvc1.%s%d.%s.%s%d", spc, p.hvcProfIDC, compatHex, tier, p.hvcLvlIDC)
		}
		return fmt.Sprintf("hvc1.%s%d.%s.%s%d.%s", spc, p.hvcProfIDC, compatHex, tier, p.hvcLvlIDC, constrStr)
	}

	profLower := strings.ToLower(p.Profile)
	var profIDC int
	var compat string
	switch {
	case strings.Contains(profLower, "main 10") || strings.Contains(profLower, "main10"):
		profIDC, compat = 2, "4"
	case strings.Contains(profLower, "still"):
		profIDC, compat = 3, "8"
	default:
		profIDC, compat = 1, "6"
	}
	lvl := p.Level
	if lvl <= 0 {
		lvl = 123 // Level 4.1 * 30 = 123
	}
	return fmt.Sprintf("hvc1.%d.%s.L%d.b0", profIDC, compat, lvl)
}

// AudioCodecString builds the RFC 6381 AAC codec string ("mp4a.40.2" for AAC-LC).
func (p *InitProbeResult) AudioCodecString() string {
	if p != nil {
		switch strings.ToLower(p.Profile) {
		case "he-aac":
			return "mp4a.40.5"
		case "he-aacv2":
			return "mp4a.40.29"
		}
	}
	return "mp4a.40.2"
}

// CodecString returns the RFC 6381 codec string appropriate for this probed stream.
func (p *InitProbeResult) CodecString() string {
	if p == nil {
		return "avc1.640028"
	}
	switch strings.ToLower(p.CodecName) {
	case "hevc", "h265":
		return p.HVCCodecString()
	case "aac", "mp3", "ac3", "eac3", "opus", "flac":
		return p.AudioCodecString()
	default:
		return p.AVCCodecString()
	}
}

type ffprobeOutput struct {
	Streams  []ffprobeStream  `json:"streams"`
	Format   ffprobeFormat    `json:"format"`
	Chapters []ffprobeChapter `json:"chapters"`
}

type ffprobeStream struct {
	Index          int               `json:"index"`
	CodecName      string            `json:"codec_name"`
	CodecLongName  string            `json:"codec_long_name"`
	CodecType      string            `json:"codec_type"`
	CodecTagString string            `json:"codec_tag_string"`
	Profile        string            `json:"profile"`
	Level          int               `json:"level"`
	Width          int               `json:"width"`
	Height         int               `json:"height"`
	CodedWidth     int               `json:"coded_width"`
	CodedHeight    int               `json:"coded_height"`
	PixFmt         string            `json:"pix_fmt"`
	ColorSpace     string            `json:"color_space"`
	ColorTransfer  string            `json:"color_transfer"`
	ColorPrimaries string            `json:"color_primaries"`
	ColorRange     string            `json:"color_range"`
	RFrameRate     string            `json:"r_frame_rate"`
	AvgFrameRate   string            `json:"avg_frame_rate"`
	SampleAspect   string            `json:"sample_aspect_ratio"`
	DisplayAspect  string            `json:"display_aspect_ratio"`
	Channels       int               `json:"channels"`
	ChannelLayout  string            `json:"channel_layout"`
	SampleRate     string            `json:"sample_rate"`
	BitRate        string            `json:"bit_rate"`
	Duration       string            `json:"duration"`
	NbFrames       string            `json:"nb_frames"`
	Disposition    ffprobeDisp       `json:"disposition"`
	Tags           map[string]string `json:"tags"`
	SideDataList   []ffprobeSideData `json:"side_data_list"`
}

type ffprobeDisp struct {
	Default int `json:"default"`
	Forced  int `json:"forced"`
}

type ffprobeSideData struct {
	SideDataType string `json:"side_data_type"`
}

type ffprobeFormat struct {
	Filename   string            `json:"filename"`
	FormatName string            `json:"format_name"`
	Duration   string            `json:"duration"`
	Size       string            `json:"size"`
	BitRate    string            `json:"bit_rate"`
	Tags       map[string]string `json:"tags"`
}

type ffprobeChapter struct {
	StartTime string            `json:"start_time"`
	EndTime   string            `json:"end_time"`
	Tags      map[string]string `json:"tags"`
}

type ffprobePackets struct {
	Packets []struct {
		PTSTime      string `json:"pts_time"`
		DurationTime string `json:"duration_time"`
	} `json:"packets"`
}

// ParseSourceProbe parses full ffprobe JSON + optional packet interval JSON into SourceProbe.
func ParseSourceProbe(fullJSON, packetsJSON []byte, filename string, sizeBytes int64) (*SourceProbe, error) {
	var raw ffprobeOutput
	if err := json.Unmarshal(fullJSON, &raw); err != nil {
		return nil, fmt.Errorf("parse ffprobe json: %w", err)
	}

	if sizeBytes == 0 && raw.Format.Size != "" {
		if n, err := strconv.ParseInt(raw.Format.Size, 10, 64); err == nil {
			sizeBytes = n
		}
	}
	if filename == "" {
		filename = filepath.Base(raw.Format.Filename)
	}

	p := &SourceProbe{
		Filename:    filename,
		SizeBytes:   sizeBytes,
		FormatName:  raw.Format.FormatName,
		DurationSec: parseFloat(raw.Format.Duration),
		BitrateBps:  parseInt64(raw.Format.BitRate),
	}

	hasVideo := false
	audioIdx := 0
	subIdx := 0

	for _, s := range raw.Streams {
		switch s.CodecType {
		case "video":
			// Skip attached cover art (e.g. MP3/M4A embedded JPEG/PNG).
			if hasVideo && s.Disposition.Default == 0 && (strings.EqualFold(s.CodecName, "mjpeg") || strings.EqualFold(s.CodecName, "png")) {
				continue
			}
			if hasVideo {
				continue
			}
			hasVideo = true
			vi := VideoStreamInfo{
				StreamIndex:    s.Index,
				CodecName:      s.CodecName,
				CodecTag:       s.CodecTagString,
				Profile:        s.Profile,
				Level:          s.Level,
				PixFmt:         s.PixFmt,
				Width:          s.Width,
				Height:         s.Height,
				RFrameRate:     s.RFrameRate,
				AvgFrameRate:   s.AvgFrameRate,
				ColorSpace:     s.ColorSpace,
				ColorTransfer:  s.ColorTransfer,
				ColorPrimaries: s.ColorPrimaries,
				ColorRange:     s.ColorRange,
				BitrateBps:     parseInt64(s.BitRate),
				DurationSec:    parseFloat(s.Duration),
				FrameCount:     parseInt64(s.NbFrames),
			}
			vi.SARNum, vi.SARDen = parseSAR(s.SampleAspect)
			vi.DAR = 16.0 / 9.0
			if vi.Width > 0 && vi.Height > 0 {
				vi.DAR = (float64(vi.Width) * float64(vi.SARNum)) / (float64(vi.Height) * float64(vi.SARDen))
			}
			rFPS := parseRate(s.RFrameRate)
			avgFPS := parseRate(s.AvgFrameRate)
			if avgFPS > 0 && avgFPS < 240 {
				vi.FPS = avgFPS
			} else if rFPS > 0 && rFPS < 240 {
				vi.FPS = rFPS
			} else if avgFPS > 0 {
				vi.FPS = avgFPS
			} else {
				vi.FPS = 24.0
			}
			vi.IsVFR = detectVFR(rFPS, avgFPS, packetsJSON)
			vi.CFR = chooseCFRRational(rFPS, vi.FPS)
			vi.Is10Bit = detect10Bit(s.PixFmt)
			vi.IsHDR, vi.HDRKind = detectHDR(s.ColorTransfer, s.ColorPrimaries, s.SideDataList)
			p.Video = vi
			if vi.DurationSec > 0 {
				p.DurationSec = vi.DurationSec
			}

		case "audio":
			sr, _ := strconv.Atoi(s.SampleRate)
			p.Audio = append(p.Audio, AudioStreamInfo{
				StreamIndex:   s.Index,
				AudioIndex:    audioIdx,
				CodecName:     s.CodecName,
				Channels:      s.Channels,
				ChannelLayout: s.ChannelLayout,
				SampleRate:    sr,
				BitrateBps:    parseInt64(s.BitRate),
				Language:      firstNonEmpty(s.Tags["language"], s.Tags["LANGUAGE"]),
				Title:         firstNonEmpty(s.Tags["title"], s.Tags["TITLE"]),
				IsDefault:     s.Disposition.Default != 0,
				IsForced:      s.Disposition.Forced != 0,
				DurationSec:   parseFloat(s.Duration),
			})
			audioIdx++

		case "subtitle":
			p.Subtitles = append(p.Subtitles, SubtitleStreamInfo{
				StreamIndex:   s.Index,
				SubtitleIndex: subIdx,
				CodecName:     s.CodecName,
				Language:      firstNonEmpty(s.Tags["language"], s.Tags["LANGUAGE"]),
				Title:         firstNonEmpty(s.Tags["title"], s.Tags["TITLE"]),
				IsDefault:     s.Disposition.Default != 0,
				IsForced:      s.Disposition.Forced != 0,
				IsBitmap:      isBitmapSubtitleCodec(s.CodecName),
			})
			subIdx++

		case "attachment":
			fname := firstNonEmpty(s.Tags["filename"], s.Tags["FILENAME"], s.Tags["title"])
			mime := firstNonEmpty(s.Tags["mimetype"], s.Tags["MIMETYPE"])
			if isFontAttachment(mime, fname) {
				p.Attachments = append(p.Attachments, AttachmentInfo{
					StreamIndex: s.Index,
					Filename:    sanitizeFontFilename(fname, s.Index),
					MimeType:    mime,
					IsFont:      true,
				})
			}
		}
	}

	for _, ch := range raw.Chapters {
		title := firstNonEmpty(ch.Tags["title"], ch.Tags["TITLE"])
		p.Chapters = append(p.Chapters, ChapterInfo{
			StartSec: parseFloat(ch.StartTime),
			EndSec:   parseFloat(ch.EndTime),
			Title:    title,
		})
	}

	if p.DurationSec > 0 {
		p.DurationMs = int64(math.Round(p.DurationSec * 1000.0))
	}
	if p.Video.BitrateBps == 0 && p.BitrateBps > 0 {
		p.Video.BitrateBps = p.BitrateBps
	}
	return p, nil
}

// ParseInitProbe parses ffprobe JSON output for an init.mp4 segment.
func ParseInitProbe(data []byte) (*InitProbeResult, error) {
	var raw ffprobeOutput
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse init probe json: %w", err)
	}
	if len(raw.Streams) == 0 {
		return nil, fmt.Errorf("init probe returned no streams")
	}
	s := raw.Streams[0]
	res := &InitProbeResult{
		CodecName:      s.CodecName,
		CodecTag:       s.CodecTagString,
		Profile:        s.Profile,
		Level:          s.Level,
		Width:          s.Width,
		Height:         s.Height,
		PixFmt:         s.PixFmt,
		Channels:       s.Channels,
		SampleRate:     int(parseInt64(s.SampleRate)),
		ColorSpace:     s.ColorSpace,
		ColorTransfer:  s.ColorTransfer,
		ColorPrimaries: s.ColorPrimaries,
	}
	fps := parseRate(s.AvgFrameRate)
	if fps <= 0 || fps >= 240 {
		fps = parseRate(s.RFrameRate)
	}
	if fps < 0 || fps >= 240 {
		fps = 0
	}
	res.FPS = fps
	return res, nil
}

func ProbeArgs(srcPath string) []string {
	return []string{
		"-v", "error",
		"-protocol_whitelist", "file,pipe,crypto,data,concat",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		"-show_chapters",
		srcPath,
	}
}

func ProbePacketsArgs(srcPath string) []string {
	return []string{
		"-v", "error",
		"-protocol_whitelist", "file,pipe,crypto,data,concat",
		"-select_streams", "v:0",
		"-read_intervals", "%+25",
		"-show_entries", "packet=pts_time,duration_time",
		"-print_format", "json",
		srcPath,
	}
}

func ProbeInitArgs(initPath string) []string {
	return []string{
		"-v", "error",
		"-protocol_whitelist", "file,pipe,crypto,data,concat",
		"-print_format", "json",
		"-show_entries",
		"stream=codec_type,codec_name,profile,level,codec_tag_string,width,height,r_frame_rate,avg_frame_rate,pix_fmt,channels,sample_rate,color_space,color_transfer,color_primaries",
		initPath,
	}
}

func parseSAR(s string) (int, int) {
	s = strings.TrimSpace(s)
	if s == "" || s == "N/A" || s == "0:1" || s == "0/1" {
		return 1, 1
	}
	s = strings.ReplaceAll(s, "/", ":")
	parts := strings.Split(s, ":")
	if len(parts) != 2 {
		return 1, 1
	}
	n, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
	d, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err1 != nil || err2 != nil || n <= 0 || d <= 0 {
		return 1, 1
	}
	return n, d
}

func parseRate(s string) float64 {
	s = strings.TrimSpace(s)
	if s == "" || s == "N/A" || s == "0/0" {
		return 0
	}
	if strings.Contains(s, "/") {
		parts := strings.SplitN(s, "/", 2)
		num, err1 := strconv.ParseFloat(parts[0], 64)
		den, err2 := strconv.ParseFloat(parts[1], 64)
		if err1 != nil || err2 != nil || den == 0 {
			return 0
		}
		return num / den
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return f
}

func detectVFR(rFPS, avgFPS float64, packetsJSON []byte) bool {
	if rFPS > 0 && avgFPS > 0 && math.Abs(avgFPS-rFPS)/rFPS > 0.015 {
		return true
	}
	if len(packetsJSON) == 0 {
		return false
	}
	var pkts ffprobePackets
	if err := json.Unmarshal(packetsJSON, &pkts); err != nil || len(pkts.Packets) < 5 {
		return false
	}
	var durs []float64
	for _, pkt := range pkts.Packets {
		d := parseFloat(pkt.DurationTime)
		if d > 0 {
			durs = append(durs, d)
		}
	}
	if len(durs) < 5 {
		return false
	}
	sort.Float64s(durs)
	median := durs[len(durs)/2]
	if median <= 0 {
		return false
	}
	for _, d := range durs {
		if math.Abs(d-median)/median > 0.05 {
			return true
		}
	}
	return false
}

func chooseCFRRational(rFPS, effFPS float64) string {
	if rFPS <= 0 || rFPS > 240 {
		rFPS = effFPS
	}
	standards := []struct {
		fps float64
		rat string
	}{
		{24000.0 / 1001.0, "24000/1001"},
		{24.0, "24"},
		{25.0, "25"},
		{30000.0 / 1001.0, "30000/1001"},
		{30.0, "30"},
		{50.0, "50"},
		{60000.0 / 1001.0, "60000/1001"},
		{60.0, "60"},
	}
	bestRat := "24"
	bestDiff := math.MaxFloat64
	for _, st := range standards {
		diff := math.Abs(rFPS - st.fps)
		if diff < bestDiff {
			bestDiff = diff
			bestRat = st.rat
		}
	}
	// If significantly outside standard CFR rates (e.g. 120fps), preserve integer rate rounded.
	if bestDiff > 0.25 && rFPS > 60.25 && rFPS <= 240 {
		return strconv.Itoa(int(math.Round(rFPS)))
	}
	return bestRat
}

func detect10Bit(pixFmt string) bool {
	pf := strings.ToLower(pixFmt)
	return strings.Contains(pf, "10") || strings.Contains(pf, "12") || strings.Contains(pf, "16")
}

func detectHDR(colorTransfer, colorPrimaries string, sideData []ffprobeSideData) (bool, string) {
	ct := strings.ToLower(strings.TrimSpace(colorTransfer))
	cp := strings.ToLower(strings.TrimSpace(colorPrimaries))
	if ct == "smpte2084" {
		return true, "hdr10"
	}
	if ct == "arib-std-b67" {
		return true, "hlg"
	}
	hasMasteringOrCLL := false
	for _, sd := range sideData {
		sdLower := strings.ToLower(sd.SideDataType)
		if strings.Contains(sdLower, "mastering display") || strings.Contains(sdLower, "content light level") {
			hasMasteringOrCLL = true
			break
		}
	}
	if hasMasteringOrCLL && cp == "bt2020" {
		return true, "hdr10"
	}
	return false, "sdr"
}

func isBitmapSubtitleCodec(codec string) bool {
	switch strings.ToLower(codec) {
	case "hdmv_pgs_subtitle", "pgssub", "dvd_subtitle", "dvdsub", "dvb_subtitle", "xsub":
		return true
	}
	return false
}

func isFontAttachment(mime, filename string) bool {
	m := strings.ToLower(mime)
	if strings.HasPrefix(m, "font/") || strings.Contains(m, "truetype") || strings.Contains(m, "opentype") {
		return true
	}
	ext := strings.ToLower(filepath.Ext(filename))
	return ext == ".ttf" || ext == ".otf" || ext == ".ttc" || ext == ".woff" || ext == ".woff2"
}

func sanitizeFontFilename(name string, streamIndex int) string {
	base := filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	base = strings.TrimSpace(base)
	base = strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, base)
	ext := filepath.Ext(base)
	stem := strings.TrimLeft(strings.TrimSuffix(base, ext), "._-")
	if stem == "" {
		extLower := strings.ToLower(ext)
		if extLower != ".ttf" && extLower != ".otf" && extLower != ".ttc" && extLower != ".woff" && extLower != ".woff2" {
			extLower = ".ttf"
		}
		return fmt.Sprintf("font_%03d%s", streamIndex, extLower)
	}
	if ext != "" {
		return stem + strings.ToLower(ext)
	}
	return stem + ".ttf"
}

func parseFloat(s string) float64 {
	f, _ := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return f
}

func parseInt64(s string) int64 {
	n, _ := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	return n
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// parseAVCCFromMP4 locates the 'avcC' box in an fMP4 init.mp4 and extracts exact H.264 profile/compat/level bytes.
func parseAVCCFromMP4(data []byte, res *InitProbeResult) {
	idx := bytes.Index(data, []byte("avcC"))
	if idx < 0 || idx+7 > len(data) {
		return
	}
	// avcC payload starts immediately after 4CC "avcC":
	// [0]=configurationVersion (1), [1]=AVCProfileIndication, [2]=profile_compatibility, [3]=AVCLevelIndication
	p := data[idx+4:]
	if p[0] != 1 {
		return
	}
	res.hasAVCC = true
	res.avcProf = p[1]
	res.avcComp = p[2]
	res.avcLvl = p[3]
	if res.CodecName == "" {
		res.CodecName = "h264"
	}
	if res.CodecTag == "" {
		res.CodecTag = "avc1"
	}
}

// parseHVCCFromMP4 locates the 'hvcC' box in an fMP4 init.mp4 and extracts exact HEVC profile/compat/tier/level/constraints.
func parseHVCCFromMP4(data []byte, res *InitProbeResult) {
	idx := bytes.Index(data, []byte("hvcC"))
	if idx < 0 || idx+4+13 > len(data) {
		return
	}
	p := data[idx+4:]
	// ISO/IEC 14496-15 §8.3.3.1.2:
	// [0]=configurationVersion (1)
	// [1]=(general_profile_space<<6)|(tier<<5)|general_profile_idc
	// [2..5]=general_profile_compatibility_flags (BE)
	// [6..11]=general_constraint_indicator_flags (6 bytes)
	// [12]=general_level_idc
	if p[0] != 1 {
		return
	}
	res.hasHVCC = true
	res.hvcProfSpc = (p[1] >> 6) & 0x03
	res.hvcTier = p[1] & 0x20
	res.hvcProfIDC = p[1] & 0x1f
	res.hvcCompat = binary.BigEndian.Uint32(p[2:6])
	copy(res.hvcConstr[:], p[6:12])
	res.hvcLvlIDC = p[12]
	if res.CodecName == "" {
		res.CodecName = "hevc"
	}
	if res.CodecTag == "" {
		res.CodecTag = "hvc1"
	}
}
