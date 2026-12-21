package transcode

import (
	"strings"
	"testing"
	"unicode/utf16"
)

func TestNormalizeSubtitleToUTF8(t *testing.T) {
	// 1. Windows-1251 Cyrillic .srt: "Привет, мир!" (0xCF = 'П', 0xEF = 'п')
	win1251 := []byte{
		0xCF, 0xF0, 0xE8, 0xE2, 0xE5, 0xF2, 0x2C, 0x20,
		0xEC, 0xE8, 0xF0, 0x21,
	}
	got := string(NormalizeSubtitleToUTF8(win1251, ".srt"))
	if got != "Привет, мир!" {
		t.Errorf("CP1251 decode=%q want %q", got, "Привет, мир!")
	}

	// 2. UTF-16LE with BOM
	wantText := "Привет"
	u16 := utf16.Encode([]rune(wantText))
	var le []byte
	le = append(le, 0xFF, 0xFE)
	for _, v := range u16 {
		le = append(le, byte(v), byte(v>>8))
	}
	if got := string(NormalizeSubtitleToUTF8(le, ".srt")); got != wantText {
		t.Errorf("UTF-16LE=%q want %q", got, wantText)
	}

	// 3. UTF-16BE with BOM
	var be []byte
	be = append(be, 0xFE, 0xFF)
	for _, v := range u16 {
		be = append(be, byte(v>>8), byte(v))
	}
	if got := string(NormalizeSubtitleToUTF8(be, ".srt")); got != wantText {
		t.Errorf("UTF-16BE=%q want %q", got, wantText)
	}

	// 4. UTF-8 with BOM
	utf8Bom := append([]byte{0xEF, 0xBB, 0xBF}, []byte("Hello")...)
	if got := string(NormalizeSubtitleToUTF8(utf8Bom, ".srt")); got != "Hello" {
		t.Errorf("UTF-8 BOM=%q want Hello", got)
	}
}

func TestGenerateHLSWebVTT(t *testing.T) {
	vtt := "WEBVTT\n\n00:00:01.000 --> 00:00:05.500\nHello world\n\n00:00:10.000 --> 00:00:11.000\nSecond cue\n"
	cues := ParseVTTCues(vtt)
	if len(cues) != 2 {
		t.Fatalf("cues=%d want 2", len(cues))
	}

	index, segs := GenerateHLSWebVTT(cues, 12.0, 4)
	if len(segs) != 3 {
		t.Fatalf("segs=%d want 3", len(segs))
	}
	if !strings.Contains(index, "#EXT-X-PLAYLIST-TYPE:VOD") || !strings.Contains(index, "seg_00002.vtt") || !strings.Contains(index, "#EXT-X-ENDLIST") {
		t.Errorf("unexpected index.m3u8:\n%s", index)
	}

	for name, content := range segs {
		wantHeader := "WEBVTT\nX-TIMESTAMP-MAP=MPEGTS:0,LOCAL=00:00:00.000\n\n"
		if !strings.HasPrefix(content, wantHeader) {
			t.Errorf("%s missing required HLS WebVTT header:\n%q", name, content)
		}
	}
	if !strings.Contains(segs["seg_00001.vtt"], "Hello world") {
		t.Errorf("seg_00001.vtt should contain overlapping cue 1:\n%s", segs["seg_00001.vtt"])
	}
	if !strings.Contains(segs["seg_00002.vtt"], "Second cue") {
		t.Errorf("seg_00002.vtt should contain cue 2:\n%s", segs["seg_00002.vtt"])
	}
}
