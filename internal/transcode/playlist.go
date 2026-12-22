package transcode

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const (
	AudioGroupID     = "audio"
	SubtitlesGroupID = "subs"
)

// MasterPlaylist defines the inputs for rendering an RFC 8216 fMP4 HLS v7 master.m3u8.
type MasterPlaylist struct {
	Variants  []PlaylistVariant
	Audio     []AudioRendition
	Subtitles []SubtitleRendition
}

type PlaylistVariant struct {
	Name             string  // e.g. "240p", "1080p", "1080p_hevc"
	URI              string  // relative: "v/1080p/index.m3u8"
	Width            int     // post-probe width
	Height           int     // post-probe height
	BandwidthBps     int64   // peak bandwidth (video peak + actual audio bitrate)
	AverageBandwidth int64   // average bandwidth (video avg + actual audio bitrate)
	Codecs           string  // post-probe RFC 6381 video codec string, e.g. "avc1.640029"
	FPS              float64 // post-probe FPS
}

type AudioRendition struct {
	Slug      string
	Name      string
	Language  string
	Channels  int
	Codecs    string // e.g. "mp4a.40.2"
	Bitrate   int64
	IsDefault bool
	URI       string // relative: "a/ru_dub/index.m3u8"
}

type SubtitleRendition struct {
	Slug      string
	Name      string
	Language  string
	IsDefault bool
	IsForced  bool
	URI       string // relative: "subs/ru_full/index.m3u8" (empty omitted from master.m3u8)
}

// RenderMasterPlaylist renders a deterministic RFC 8216 #EXT-X-VERSION:7 master.m3u8.
// Variants are sorted strictly by BANDWIDTH ascending. Exactly one audio track gets DEFAULT=YES.
func RenderMasterPlaylist(pl MasterPlaylist) string {
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	b.WriteString("#EXT-X-VERSION:7\n")
	b.WriteString("#EXT-X-INDEPENDENT-SEGMENTS\n")

	hasAudio := len(pl.Audio) > 0
	hasSubs := false
	for _, s := range pl.Subtitles {
		if strings.TrimSpace(s.URI) != "" {
			hasSubs = true
			break
		}
	}

	if hasAudio {
		// Ensure exactly one audio track is marked DEFAULT=YES (first default, or index 0).
		defaultIdx := -1
		for i, a := range pl.Audio {
			if a.IsDefault {
				defaultIdx = i
				break
			}
		}
		if defaultIdx < 0 {
			defaultIdx = 0
		}

		for i, a := range pl.Audio {
			ch := a.Channels
			if ch <= 0 {
				ch = 2
			}
			lang := a.Language
			if lang == "" {
				lang = "und"
			}
			def := "NO"
			if i == defaultIdx {
				def = "YES"
			}
			b.WriteString("\n")
			b.WriteString(fmt.Sprintf(
				"#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"%s\",NAME=\"%s\",LANGUAGE=\"%s\",DEFAULT=%s,AUTOSELECT=YES,CHANNELS=\"%d\",URI=\"%s\"\n",
				AudioGroupID, escapeM3U8Attr(a.Name), lang, def, ch, a.URI,
			))
		}
	}

	if hasSubs {
		wroteSubHeader := false
		for _, s := range pl.Subtitles {
			if strings.TrimSpace(s.URI) == "" {
				continue
			}
			if !wroteSubHeader {
				b.WriteString("\n")
				wroteSubHeader = true
			}
			lang := s.Language
			if lang == "" {
				lang = "und"
			}
			def := "NO"
			if s.IsDefault {
				def = "YES"
			}
			forced := "NO"
			if s.IsForced {
				forced = "YES"
			}
			b.WriteString(fmt.Sprintf(
				"#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID=\"%s\",NAME=\"%s\",LANGUAGE=\"%s\",DEFAULT=%s,AUTOSELECT=YES,FORCED=%s,URI=\"%s\"\n",
				SubtitlesGroupID, escapeM3U8Attr(s.Name), lang, def, forced, s.URI,
			))
		}
	}

	// Compute actual audio bitrate to include in CODECS string (preferring the default audio track).
	audioCodec := ""
	if hasAudio {
		for _, a := range pl.Audio {
			if a.IsDefault && a.Codecs != "" {
				audioCodec = a.Codecs
				break
			}
		}
		if audioCodec == "" {
			audioCodec = pl.Audio[0].Codecs
		}
		if audioCodec == "" {
			audioCodec = "mp4a.40.2"
		}
	}

	variants := make([]PlaylistVariant, len(pl.Variants))
	copy(variants, pl.Variants)
	sort.SliceStable(variants, func(i, j int) bool {
		if variants[i].BandwidthBps != variants[j].BandwidthBps {
			return variants[i].BandwidthBps < variants[j].BandwidthBps
		}
		if variants[i].AverageBandwidth != variants[j].AverageBandwidth {
			return variants[i].AverageBandwidth < variants[j].AverageBandwidth
		}
		return variants[i].Name < variants[j].Name
	})

	for _, v := range variants {
		avg := v.AverageBandwidth
		if avg <= 0 {
			avg = v.BandwidthBps
		}
		bw := v.BandwidthBps
		if bw < avg {
			bw = avg
		}
		codecs := v.Codecs
		if hasAudio && audioCodec != "" && codecs != "" {
			codecs = codecs + "," + audioCodec
		}
		fps := v.FPS
		if fps <= 0 {
			fps = 24.0
		}

		b.WriteString("\n")
		var attrs []string
		attrs = append(attrs,
			fmt.Sprintf("BANDWIDTH=%d", bw),
			fmt.Sprintf("AVERAGE-BANDWIDTH=%d", avg),
			fmt.Sprintf("RESOLUTION=%dx%d", v.Width, v.Height),
			fmt.Sprintf("FRAME-RATE=%.3f", fps),
		)
		if codecs != "" {
			attrs = append(attrs, fmt.Sprintf("CODECS=\"%s\"", codecs))
		}
		if hasAudio {
			attrs = append(attrs, fmt.Sprintf("AUDIO=\"%s\"", AudioGroupID))
		}
		if hasSubs {
			attrs = append(attrs, fmt.Sprintf("SUBTITLES=\"%s\"", SubtitlesGroupID))
		}
		attrs = append(attrs, "CLOSED-CAPTIONS=NONE")

		b.WriteString("#EXT-X-STREAM-INF:" + strings.Join(attrs, ",") + "\n")
		b.WriteString(v.URI + "\n")
	}

	return b.String()
}

func escapeM3U8Attr(s string) string {
	s = strings.ReplaceAll(s, `"`, `'`)
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}

type MediaPlaylistInfo struct {
	Version        int
	TargetDuration int
	HasMap         bool
	InitURI        string
	Segments       []SegmentEntry
	HasEndlist     bool
}

type SegmentEntry struct {
	URI         string
	DurationSec float64
}

// ParseMediaPlaylist parses an RFC 8216 media playlist (v/*/index.m3u8 or a/*/index.m3u8).
func ParseMediaPlaylist(content string) (*MediaPlaylistInfo, error) {
	info := &MediaPlaylistInfo{}
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "#EXTM3U" {
		return nil, fmt.Errorf("missing #EXTM3U header")
	}

	pendingDur := -1.0
	for _, raw := range lines[1:] {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "#EXT-X-VERSION:"):
			info.Version, _ = strconv.Atoi(strings.TrimPrefix(line, "#EXT-X-VERSION:"))
		case strings.HasPrefix(line, "#EXT-X-TARGETDURATION:"):
			info.TargetDuration, _ = strconv.Atoi(strings.TrimPrefix(line, "#EXT-X-TARGETDURATION:"))
		case strings.HasPrefix(line, "#EXT-X-MAP:"):
			info.HasMap = true
			if idx := strings.Index(line, `URI="`); idx >= 0 {
				rest := line[idx+5:]
				if end := strings.IndexByte(rest, '"'); end >= 0 {
					info.InitURI = rest[:end]
				}
			}
		case strings.HasPrefix(line, "#EXTINF:"):
			val := strings.TrimPrefix(line, "#EXTINF:")
			if comma := strings.IndexByte(val, ','); comma >= 0 {
				val = val[:comma]
			}
			if d, err := strconv.ParseFloat(strings.TrimSpace(val), 64); err == nil {
				pendingDur = d
			}
		case line == "#EXT-X-ENDLIST":
			info.HasEndlist = true
		case strings.HasPrefix(line, "#"):
			continue
		default:
			dur := pendingDur
			if dur <= 0 {
				dur = 4.0
			}
			info.Segments = append(info.Segments, SegmentEntry{
				URI:         line,
				DurationSec: dur,
			})
			pendingDur = -1.0
		}
	}
	return info, nil
}

// ComputeVariantBandwidths derives real RFC 8216 peak and average bandwidths from generated
// fMP4 segment sizes and actual audio bitrate (never using a hardcoded audio constant).
func ComputeVariantBandwidths(variantDir string, pl *MediaPlaylistInfo, durationSec float64, audioBitrateBps, fallbackMaxBps, fallbackAvgBps int64) (peakBps, avgBps int64, segCount int, totalBytes int64) {
	var maxSegBps float64
	var totalDur float64
	var count int

	if pl != nil {
		for _, seg := range pl.Segments {
			info, err := os.Stat(filepath.Join(variantDir, filepath.FromSlash(seg.URI)))
			if err != nil {
				continue
			}
			count++
			totalBytes += info.Size()
			totalDur += seg.DurationSec
			if seg.DurationSec > 0 {
				segBps := float64(info.Size()*8) / seg.DurationSec
				if segBps > maxSegBps {
					maxSegBps = segBps
				}
			}
		}
	}

	if totalDur <= 0 {
		totalDur = durationSec
	}
	if totalDur <= 0 {
		totalDur = 1.0
	}

	if maxSegBps > 0 {
		peakBps = int64(math.Ceil(maxSegBps * 1.04)) // +4% RFC 8216 headroom
	} else if fallbackMaxBps > 0 {
		peakBps = fallbackMaxBps
	} else {
		peakBps = 500_000
	}

	if totalBytes > 0 {
		avgBps = int64(math.Round(float64(totalBytes*8) / totalDur))
	} else if fallbackAvgBps > 0 {
		avgBps = fallbackAvgBps
	} else {
		avgBps = peakBps
	}

	// Cap advertised peak only if fallback is reasonable? No — never under-report actual peak.
	peakBps += audioBitrateBps
	avgBps += audioBitrateBps
	if peakBps < avgBps {
		peakBps = avgBps
	}
	return peakBps, avgBps, count, totalBytes
}

// DefaultPackedChunkBytes is the maximum consolidated fMP4 chunk size (48 MiB < 120 MiB buckets.ru limit).
const DefaultPackedChunkBytes int64 = 48 << 20

// PackHLSStageByterange consolidates individual fMP4 .m4s segments inside stageDir into
// one or more seg_00000.m4s, seg_00001.m4s files (each <= maxChunkBytes) and rewrites
// index.m3u8 with RFC 8216 #EXT-X-BYTERANGE:<len>@<offset>. Returns media segment count.
func PackHLSStageByterange(stageDir string, maxChunkBytes int64) (int, error) {
	playlistPath := filepath.Join(stageDir, "index.m3u8")
	initPath := filepath.Join(stageDir, "init.mp4")
	if _, err := os.Stat(playlistPath); err != nil {
		return 0, err
	}
	if _, err := os.Stat(initPath); err != nil {
		return 0, err
	}

	rawBytes, err := os.ReadFile(playlistPath)
	if err != nil {
		return 0, err
	}
	lines := strings.Split(strings.ReplaceAll(string(rawBytes), "\r\n", "\n"), "\n")

	var header []string
	type segRef struct {
		extinf string
		name   string
	}
	var segs []segRef
	var pendingExtinf string
	sawByterange := false

	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "#EXTINF:"):
			pendingExtinf = line
		case strings.HasPrefix(line, "#EXT-X-BYTERANGE:"):
			sawByterange = true
		case !strings.HasPrefix(line, "#") && strings.HasSuffix(line, ".m4s"):
			segs = append(segs, segRef{extinf: pendingExtinf, name: line})
			pendingExtinf = ""
		case line == "#EXT-X-ENDLIST":
			continue
		case strings.HasPrefix(line, "#EXT-X-MAP:"):
			continue
		default:
			header = append(header, line)
		}
	}

	if sawByterange || len(segs) <= 1 {
		return len(segs), nil
	}

	chunkLimit := maxChunkBytes
	if chunkLimit < 1024 {
		chunkLimit = 1024
	}
	if chunkLimit > 100<<20 {
		chunkLimit = 100 << 20
	}

	outLines := make([]string, 0, len(header)+len(segs)*3+2)
	outLines = append(outLines, header...)
	outLines = append(outLines, `#EXT-X-MAP:URI="init.mp4"`)

	chunkIdx := 0
	var curBuf []byte
	curName := fmt.Sprintf("seg_%05d.m4s", chunkIdx)
	created := make(map[string]bool)
	var srcNames []string

	for _, seg := range segs {
		data, rerr := os.ReadFile(filepath.Join(stageDir, filepath.FromSlash(seg.name)))
		if rerr != nil {
			return 0, fmt.Errorf("read segment %s: %w", seg.name, rerr)
		}
		if len(curBuf) > 0 && int64(len(curBuf))+int64(len(data)) > chunkLimit {
			if werr := os.WriteFile(filepath.Join(stageDir, curName), curBuf, 0o644); werr != nil {
				return 0, werr
			}
			created[curName] = true
			chunkIdx++
			curBuf = curBuf[:0]
			curName = fmt.Sprintf("seg_%05d.m4s", chunkIdx)
		}
		offset := len(curBuf)
		curBuf = append(curBuf, data...)
		if seg.extinf != "" {
			outLines = append(outLines, seg.extinf)
		}
		outLines = append(outLines, fmt.Sprintf("#EXT-X-BYTERANGE:%d@%d", len(data), offset))
		outLines = append(outLines, curName)
		srcNames = append(srcNames, seg.name)
	}
	if len(curBuf) > 0 {
		if werr := os.WriteFile(filepath.Join(stageDir, curName), curBuf, 0o644); werr != nil {
			return 0, werr
		}
		created[curName] = true
	}
	outLines = append(outLines, "#EXT-X-ENDLIST")

	tmpM3U8 := playlistPath + ".tmp"
	if err := os.WriteFile(tmpM3U8, []byte(strings.Join(outLines, "\n")+"\n"), 0o644); err != nil {
		return 0, err
	}
	if err := os.Rename(tmpM3U8, playlistPath); err != nil {
		_ = os.Remove(tmpM3U8)
		return 0, err
	}

	for _, oldName := range srcNames {
		if !created[oldName] {
			_ = os.Remove(filepath.Join(stageDir, filepath.FromSlash(oldName)))
		}
	}
	return len(segs), nil
}
