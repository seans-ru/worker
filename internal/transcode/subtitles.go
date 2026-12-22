package transcode

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

type ExternalSubtitleInput struct {
	Path      string
	Language  string
	Label     string
	Flags     []string
	SubKind   string // full | signs | forced | sdh
	TrackName string
}

type VTTCue struct {
	StartSec float64
	EndSec   float64
	Payload  string
}

var cp1251Table = [128]rune{
	0x0402, 0x0403, 0x201A, 0x0453, 0x201E, 0x2026, 0x2020, 0x2021,
	0x20AC, 0x2030, 0x0409, 0x2039, 0x040A, 0x040C, 0x040B, 0x040F,
	0x0452, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014,
	0x0098, 0x2122, 0x0459, 0x203A, 0x045A, 0x045C, 0x045B, 0x045F,
	0x00A0, 0x040E, 0x045E, 0x0408, 0x00A4, 0x0490, 0x00A6, 0x00A7,
	0x0401, 0x00A9, 0x0404, 0x00AB, 0x00AC, 0x00AD, 0x00AE, 0x0407,
	0x00B0, 0x00B1, 0x0406, 0x0456, 0x0491, 0x00B5, 0x00B6, 0x00B7,
	0x0451, 0x2116, 0x0454, 0x00BB, 0x0458, 0x0405, 0x0455, 0x0457,
	0x0410, 0x0411, 0x0412, 0x0413, 0x0414, 0x0415, 0x0416, 0x0417,
	0x0418, 0x0419, 0x041A, 0x041B, 0x041C, 0x041D, 0x041E, 0x041F,
	0x0420, 0x0421, 0x0422, 0x0423, 0x0424, 0x0425, 0x0426, 0x0427,
	0x0428, 0x0429, 0x042A, 0x042B, 0x042C, 0x042D, 0x042E, 0x042F,
	0x0430, 0x0431, 0x0432, 0x0433, 0x0434, 0x0435, 0x0436, 0x0437,
	0x0438, 0x0439, 0x043A, 0x043B, 0x043C, 0x043D, 0x043E, 0x043F,
	0x0440, 0x0441, 0x0442, 0x0443, 0x0444, 0x0445, 0x0446, 0x0447,
	0x0448, 0x0449, 0x044A, 0x044B, 0x044C, 0x044D, 0x044E, 0x044F,
}

// NormalizeSubtitleToUTF8 converts UTF-8 BOM, UTF-16LE/BE, or Windows-1251 (CP1251) subtitle bytes to UTF-8.
func NormalizeSubtitleToUTF8(raw []byte, ext string) []byte {
	if len(raw) == 0 {
		return nil
	}
	// UTF-8 BOM
	if len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF {
		body := raw[3:]
		if utf8.Valid(body) {
			return body
		}
		raw = body
	}
	// UTF-16LE BOM
	if len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE {
		return decodeUTF16(raw[2:], true)
	}
	// UTF-16BE BOM
	if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
		return decodeUTF16(raw[2:], false)
	}
	if utf8.Valid(raw) {
		return raw
	}
	// Non-UTF-8 bytes (e.g. Windows-1251 .srt/.ass): decode CP1251 for Cyrillic/legacy subtitle files.
	_ = ext
	var b strings.Builder
	b.Grow(len(raw) * 2)
	for _, c := range raw {
		if c < 0x80 {
			b.WriteByte(c)
		} else {
			b.WriteRune(cp1251Table[c-0x80])
		}
	}
	return []byte(b.String())
}

func decodeUTF16(data []byte, littleEndian bool) []byte {
	n := len(data) / 2
	u16 := make([]uint16, n)
	for i := 0; i < n; i++ {
		if littleEndian {
			u16[i] = uint16(data[2*i]) | uint16(data[2*i+1])<<8
		} else {
			u16[i] = uint16(data[2*i])<<8 | uint16(data[2*i+1])
		}
	}
	runes := utf16.Decode(u16)
	var b strings.Builder
	b.Grow(len(runes))
	for _, r := range runes {
		b.WriteRune(r)
	}
	return []byte(b.String())
}

var reVTTTimestamp = regexp.MustCompile(`(?:(\d{1,2}):)?(\d{2}):(\d{2})\.(\d{3})`)

// ParseVTTCues parses WebVTT cue timestamps and text payloads.
func ParseVTTCues(vttText string) []VTTCue {
	normalized := strings.ReplaceAll(vttText, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	blocks := strings.Split(normalized, "\n\n")

	var cues []VTTCue
	for _, block := range blocks {
		lines := strings.Split(block, "\n")
		for i, line := range lines {
			if !strings.Contains(line, "-->") {
				continue
			}
			parts := strings.SplitN(line, "-->", 2)
			if len(parts) != 2 {
				continue
			}
			start, ok1 := parseVTTTime(parts[0])
			endTok := strings.Fields(strings.TrimSpace(parts[1]))
			if !ok1 || len(endTok) == 0 {
				continue
			}
			end, ok2 := parseVTTTime(endTok[0])
			if !ok2 || end <= start {
				continue
			}
			payload := ""
			if i+1 < len(lines) {
				payload = strings.TrimSpace(strings.Join(lines[i+1:], "\n"))
			}
			cues = append(cues, VTTCue{
				StartSec: start,
				EndSec:   end,
				Payload:  payload,
			})
			break
		}
	}
	return cues
}

func parseVTTTime(s string) (float64, bool) {
	m := reVTTTimestamp.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, false
	}
	h := 0
	if m[1] != "" {
		h, _ = strconv.Atoi(m[1])
	}
	min, _ := strconv.Atoi(m[2])
	sec, _ := strconv.Atoi(m[3])
	ms, _ := strconv.Atoi(m[4])
	return float64(h*3600+min*60+sec) + float64(ms)/1000.0, true
}

func formatVTTTime(sec float64) string {
	if sec < 0 {
		sec = 0
	}
	totalMs := int64(math.Round(sec * 1000.0))
	h := totalMs / 3_600_000
	rem := totalMs % 3_600_000
	m := rem / 60_000
	rem %= 60_000
	s := rem / 1000
	ms := rem % 1000
	return fmt.Sprintf("%02d:%02d:%02d.%03d", h, m, s, ms)
}

// GenerateHLSWebVTT deterministically segments WebVTT cues into HLS WebVTT segments
// matching the exact segment duration/count of the video timeline.
// Every segment starts with WEBVTT + X-TIMESTAMP-MAP=MPEGTS:0,LOCAL=00:00:00.000.
func GenerateHLSWebVTT(cues []VTTCue, durationSec float64, segmentSec int) (string, map[string]string) {
	if segmentSec < 1 {
		segmentSec = 4
	}
	if durationSec <= 0 {
		durationSec = float64(segmentSec)
	}
	segF := float64(segmentSec)
	segCount := int(math.Ceil(durationSec / segF))
	if segCount < 1 {
		segCount = 1
	}

	targetDur := int(math.Ceil(durationSec / float64(segCount)))
	if targetDur < segmentSec {
		targetDur = segmentSec
	}

	segments := make(map[string]string, segCount)
	var m3u8 strings.Builder
	m3u8.WriteString("#EXTM3U\n")
	m3u8.WriteString(fmt.Sprintf("#EXT-X-TARGETDURATION:%d\n", targetDur))
	m3u8.WriteString("#EXT-X-MEDIA-SEQUENCE:0\n")
	m3u8.WriteString("#EXT-X-PLAYLIST-TYPE:VOD\n")

	for idx := 0; idx < segCount; idx++ {
		segStart := float64(idx) * segF
		segEnd := float64(idx+1) * segF
		if segEnd > durationSec {
			segEnd = durationSec
		}
		segDur := segEnd - segStart
		if segDur <= 0 {
			segDur = segF
		}

		var sb strings.Builder
		sb.WriteString("WEBVTT\nX-TIMESTAMP-MAP=MPEGTS:0,LOCAL=00:00:00.000\n\n")

		cueNum := 1
		for _, c := range cues {
			if c.EndSec <= segStart || c.StartSec >= segEnd {
				continue
			}
			localStart := math.Max(0, c.StartSec-segStart)
			localEnd := math.Min(segDur, c.EndSec-segStart)
			if localEnd <= localStart {
				continue
			}
			sb.WriteString(fmt.Sprintf("%s --> %s\n", formatVTTTime(localStart), formatVTTTime(localEnd)))
			if c.Payload != "" {
				sb.WriteString(c.Payload)
				sb.WriteString("\n")
			}
			sb.WriteString("\n")
			cueNum++
		}
		_ = cueNum

		segName := fmt.Sprintf("seg_%05d.vtt", idx)
		segments[segName] = sb.String()
		m3u8.WriteString(fmt.Sprintf("#EXTINF:%.6f,\n%s\n", segDur, segName))
	}

	m3u8.WriteString("#EXT-X-ENDLIST\n")
	return m3u8.String(), segments
}

type subCandidate struct {
	slugHint string
	language string
	label    string
	flags    []string
	subKind  string
	isForced bool
	isDef    bool

	// Either embedded stream OR external file
	embeddedIdx  int
	embeddedCod  string
	externalPath string
}

// ExtractSubtitlesAndFonts extracts embedded + external subtitles (normalizing .srt/.ass/.ssa to UTF-8,
// producing WebVTT, optional segmented HLS WebVTT) and embedded/external fonts into outDir/subs/.
func ExtractSubtitlesAndFonts(
	ctx context.Context,
	ffmpegPath string,
	srcPath string,
	outDir string,
	probe *SourceProbe,
	externalSubs []ExternalSubtitleInput,
	externalFonts []string,
	segmentSec int,
	includeHLSWebVTT bool,
) ([]ManifestSubtitleTrack, []ManifestFont, error) {
	if ffmpegPath == "" {
		ffmpegPath = "ffmpeg"
	}
	subsRoot := filepath.Join(outDir, "subs")
	if err := os.MkdirAll(subsRoot, 0o755); err != nil {
		return nil, nil, fmt.Errorf("mkdir subs: %w", err)
	}

	usedSlugs := map[string]int{}
	allocSlug := func(lang, kind string) string {
		lang = normalizeSubLang(lang)
		if lang == "" {
			lang = "und"
		}
		kind = normalizeSubKind(kind)
		base := sanitizeSlug(lang + "_" + kind)
		if base == "" {
			base = "und_full"
		}
		if _, exists := usedSlugs[base]; !exists {
			usedSlugs[base] = 1
			return base
		}
		for n := 2; ; n++ {
			cand := sanitizeSlug(fmt.Sprintf("%s_%d", base, n))
			if _, exists := usedSlugs[cand]; !exists {
				usedSlugs[base] = n
				return cand
			}
		}
	}

	var candidates []subCandidate
	for _, s := range probe.Subtitles {
		if s.IsBitmap {
			continue
		}
		kind := "full"
		if s.IsForced {
			kind = "forced"
		} else if strings.Contains(strings.ToLower(s.Title), "sign") || strings.Contains(strings.ToLower(s.Title), "надпис") {
			kind = "signs"
		} else if strings.Contains(strings.ToLower(s.Title), "sdh") {
			kind = "sdh"
		}
		label := s.Title
		if label == "" {
			label = defaultSubLabel(s.Language, kind)
		}
		var flags []string
		if kind != "full" {
			flags = append(flags, kind)
		}
		candidates = append(candidates, subCandidate{
			language:    s.Language,
			label:       label,
			flags:       flags,
			subKind:     kind,
			isForced:    s.IsForced || kind == "forced",
			isDef:       s.IsDefault,
			embeddedIdx: s.SubtitleIndex,
			embeddedCod: s.CodecName,
		})
	}

	for _, ext := range externalSubs {
		if ext.Path == "" {
			continue
		}
		if _, err := os.Stat(ext.Path); err != nil {
			continue
		}
		kind := ext.SubKind
		isForced := kind == "forced"
		for _, f := range ext.Flags {
			if strings.EqualFold(f, "forced") {
				isForced = true
			}
		}
		label := ext.Label
		if label == "" {
			label = ext.TrackName
		}
		if label == "" {
			label = defaultSubLabel(ext.Language, kind)
		}
		candidates = append(candidates, subCandidate{
			language:     ext.Language,
			label:        label,
			flags:        ext.Flags,
			subKind:      kind,
			isForced:     isForced,
			embeddedIdx:  -1,
			embeddedCod:  strings.TrimPrefix(strings.ToLower(filepath.Ext(ext.Path)), "."),
			externalPath: ext.Path,
		})
	}

	tracks := make([]ManifestSubtitleTrack, 0, len(candidates))
	for _, c := range candidates {
		slug := allocSlug(c.language, c.subKind)
		subDir := filepath.Join(subsRoot, slug)
		if err := os.MkdirAll(subDir, 0o755); err != nil {
			return nil, nil, fmt.Errorf("mkdir sub %s: %w", slug, err)
		}

		origExt := subtitleExtForCodec(c.embeddedCod)
		origPath := filepath.Join(subDir, "subtitles."+origExt)
		vttPath := filepath.Join(subDir, "subtitles.vtt")

		if c.externalPath != "" {
			raw, err := os.ReadFile(c.externalPath)
			if err != nil {
				return nil, nil, fmt.Errorf("read external sub %s: %w", c.externalPath, err)
			}
			utf8Bytes := NormalizeSubtitleToUTF8(raw, origExt)
			if err := os.WriteFile(origPath, utf8Bytes, 0o644); err != nil {
				return nil, nil, fmt.Errorf("write normalized sub %s: %w", origPath, err)
			}
		} else {
			args := SubtitleExtractArgs(srcPath, c.embeddedIdx, c.embeddedCod, origPath)
			if out, err := exec.CommandContext(ctx, ffmpegPath, args...).CombinedOutput(); err != nil {
				return nil, nil, fmt.Errorf("extract embedded sub %d: %w: %s", c.embeddedIdx, err, strings.TrimSpace(string(out)))
			}
			// Ensure extracted text file is UTF-8 without BOM.
			if raw, err := os.ReadFile(origPath); err == nil {
				_ = os.WriteFile(origPath, NormalizeSubtitleToUTF8(raw, origExt), 0o644)
			}
		}

		// Produce WebVTT (if input wasn't already .vtt, convert via ffmpeg).
		if origExt == "vtt" {
			data, _ := os.ReadFile(origPath)
			if err := os.WriteFile(vttPath, data, 0o644); err != nil {
				return nil, nil, fmt.Errorf("write vtt copy: %w", err)
			}
		} else {
			args := SubtitleWebVTTArgs(origPath, vttPath)
			if out, err := exec.CommandContext(ctx, ffmpegPath, args...).CombinedOutput(); err != nil {
				return nil, nil, fmt.Errorf("convert sub %s to webvtt: %w: %s", slug, err, strings.TrimSpace(string(out)))
			}
		}

		var assKey, srtKey, vttKey, hlsKey *string
		switch origExt {
		case "ass", "ssa":
			k := fmt.Sprintf("subs/%s/subtitles.%s", slug, origExt)
			assKey = &k
		case "srt":
			k := fmt.Sprintf("subs/%s/subtitles.srt", slug)
			srtKey = &k
		}
		vk := fmt.Sprintf("subs/%s/subtitles.vtt", slug)
		vttKey = &vk

		if includeHLSWebVTT {
			vttBytes, err := os.ReadFile(vttPath)
			if err == nil {
				cues := ParseVTTCues(string(vttBytes))
				indexM3U8, segs := GenerateHLSWebVTT(cues, probe.DurationSec, segmentSec)
				for name, content := range segs {
					if err := os.WriteFile(filepath.Join(subDir, name), []byte(content), 0o644); err != nil {
						return nil, nil, fmt.Errorf("write hls vtt seg %s: %w", name, err)
					}
				}
				if err := os.WriteFile(filepath.Join(subDir, "index.m3u8"), []byte(indexM3U8), 0o644); err != nil {
					return nil, nil, fmt.Errorf("write hls vtt index: %w", err)
				}
				hk := fmt.Sprintf("subs/%s/index.m3u8", slug)
				hlsKey = &hk
			}
		}

		var trackSize int64
		if entries, derr := os.ReadDir(subDir); derr == nil {
			for _, ent := range entries {
				if ent.IsDir() {
					continue
				}
				if info, err := ent.Info(); err == nil {
					trackSize += info.Size()
				}
			}
		} else {
			for _, fname := range []string{"subtitles.ass", "subtitles.ssa", "subtitles.srt", "subtitles.vtt"} {
				if info, err := os.Stat(filepath.Join(subDir, fname)); err == nil {
					trackSize += info.Size()
				}
			}
		}

		langNorm := normalizeSubLang(c.language)
		if langNorm == "" {
			langNorm = "und"
		}
		trackFlags := c.flags
		if trackFlags == nil {
			trackFlags = []string{}
		}
		tracks = append(tracks, ManifestSubtitleTrack{
			Slug:           slug,
			Language:       langNorm,
			Label:          c.label,
			Flags:          trackFlags,
			IsDefault:      c.isDef,
			IsForced:       c.isForced,
			VTTKey:         vttKey,
			ASSKey:         assKey,
			SRTKey:         srtKey,
			HLSPlaylistKey: hlsKey,
			SizeBytes:      trackSize,
		})
	}

	// Extract embedded MKV font attachments + external fonts.
	fontDir := filepath.Join(subsRoot, "fonts")
	var fonts []ManifestFont
	usedFonts := map[string]int{}

	allocFontName := func(rawName string) string {
		clean := sanitizeFontFilename(rawName, len(usedFonts))
		ext := filepath.Ext(clean)
		stem := strings.TrimSuffix(clean, ext)
		if _, ok := usedFonts[strings.ToLower(clean)]; !ok {
			usedFonts[strings.ToLower(clean)] = 1
			return clean
		}
		for n := 2; ; n++ {
			cand := fmt.Sprintf("%s_%d%s", stem, n, ext)
			if _, ok := usedFonts[strings.ToLower(cand)]; !ok {
				usedFonts[strings.ToLower(cand)] = n
				return cand
			}
		}
	}

	if len(probe.Attachments) > 0 {
		if err := os.MkdirAll(fontDir, 0o755); err != nil {
			return nil, nil, fmt.Errorf("mkdir fonts: %w", err)
		}
		for _, att := range probe.Attachments {
			fname := allocFontName(att.Filename)
			outPath := filepath.Join(fontDir, fname)
			args := FontExtractArgs(srcPath, att.StreamIndex, outPath)
			_ = exec.CommandContext(ctx, ffmpegPath, args...).Run()
			if info, err := os.Stat(outPath); err == nil && info.Size() > 0 {
				fonts = append(fonts, ManifestFont{
					Name:      fname,
					Key:       "subs/fonts/" + fname,
					SizeBytes: info.Size(),
				})
			}
		}
	}

	if len(externalFonts) > 0 {
		if err := os.MkdirAll(fontDir, 0o755); err != nil {
			return nil, nil, fmt.Errorf("mkdir external fonts: %w", err)
		}
		for _, fp := range externalFonts {
			raw, err := os.ReadFile(fp)
			if err != nil || len(raw) == 0 {
				continue
			}
			fname := allocFontName(filepath.Base(fp))
			outPath := filepath.Join(fontDir, fname)
			if err := os.WriteFile(outPath, raw, 0o644); err != nil {
				return nil, nil, fmt.Errorf("write font %s: %w", fname, err)
			}
			fonts = append(fonts, ManifestFont{
				Name:      fname,
				Key:       "subs/fonts/" + fname,
				SizeBytes: int64(len(raw)),
			})
		}
	}

	return tracks, fonts, nil
}

func subtitleExtForCodec(codec string) string {
	switch strings.ToLower(codec) {
	case "ass":
		return "ass"
	case "ssa":
		return "ssa"
	case "webvtt", "vtt":
		return "vtt"
	case "subrip", "srt", "mov_text", "tx3g", "text":
		return "srt"
	default:
		if codec != "" {
			return sanitizeSlug(codec)
		}
		return "srt"
	}
}

func normalizeSubLang(lang string) string {
	l := strings.ToLower(strings.TrimSpace(lang))
	switch l {
	case "", "und", "unknown":
		return ""
	case "rus", "ru", "russian":
		return "ru"
	case "eng", "en", "english":
		return "en"
	case "ukr", "uk", "ua", "ukrainian":
		return "uk"
	case "jpn", "ja", "japanese":
		return "ja"
	case "ger", "deu", "de", "german":
		return "de"
	case "fre", "fra", "fr", "french":
		return "fr"
	case "spa", "es", "spanish":
		return "es"
	case "ita", "it", "italian":
		return "it"
	case "kor", "ko", "korean":
		return "ko"
	case "chi", "zho", "zh", "chinese":
		return "zh"
	}
	if len(l) >= 2 {
		return sanitizeSlug(l[:2])
	}
	return sanitizeSlug(l)
}

func normalizeSubKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "signs", "sign":
		return "signs"
	case "forced":
		return "forced"
	case "sdh":
		return "sdh"
	default:
		return "full"
	}
}

func defaultSubLabel(lang, kind string) string {
	l := strings.ToLower(lang)
	switch {
	case l == "ru" && kind == "signs":
		return "Русские (надписи)"
	case l == "ru" && kind == "forced":
		return "Русские (принудительные)"
	case l == "ru" && kind == "sdh":
		return "Русские (SDH)"
	case l == "ru":
		return "Русские (полные)"
	case l == "en" && kind == "signs":
		return "English (Signs)"
	case l == "en" && kind == "forced":
		return "English (Forced)"
	case l == "en" && kind == "sdh":
		return "English (SDH)"
	case l == "en":
		return "English (Full)"
	default:
		if lang == "" {
			return "Subtitles"
		}
		return strings.ToUpper(lang) + " (" + kind + ")"
	}
}

func sanitizeSlug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) && r <= unicode.MaxASCII || unicode.IsDigit(r) || r == '_' || r == '-' {
			b.WriteRune(r)
		} else if r == ' ' || r == '.' || r == '/' {
			b.WriteRune('_')
		}
	}
	out := strings.Trim(b.String(), "_-")
	if len(out) > 48 {
		out = out[:48]
	}
	if len(out) == 1 {
		out = "t_" + out
	}
	return out
}
