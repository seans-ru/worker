package transcode

import (
	"strings"
	"testing"
)

func TestRenderMasterPlaylist_Contract(t *testing.T) {
	// Intentionally pass variants out of order (1080p before 240p) to verify strict BANDWIDTH ascending sort.
	m3u8 := RenderMasterPlaylist(MasterPlaylist{
		Audio: []AudioRendition{
			{Slug: "ru_dub", Name: "Дубляж (AniLibria)", Language: "ru", Channels: 2, Codecs: "mp4a.40.2", Bitrate: 160_000, IsDefault: true, URI: "a/ru_dub/index.m3u8"},
			{Slug: "ja_orig", Name: "Оригинал (JA)", Language: "ja", Channels: 2, Codecs: "mp4a.40.2", Bitrate: 160_000, IsDefault: false, URI: "a/ja_orig/index.m3u8"},
		},
		Subtitles: []SubtitleRendition{
			{Slug: "ru_full", Name: "Русские (полные)", Language: "ru", IsForced: false, URI: "subs/ru_full/index.m3u8"},
			{Slug: "en_signs", Name: "English (Signs)", Language: "en", IsForced: true, URI: "subs/en_signs/index.m3u8"},
			{Slug: "ass_only", Name: "ASS Only", Language: "ru", URI: ""}, // must be omitted from master.m3u8
		},
		Variants: []PlaylistVariant{
			{Name: "1080p", URI: "v/1080p/index.m3u8", Width: 1920, Height: 1080, BandwidthBps: 6_250_000, AverageBandwidth: 5_160_000, Codecs: "avc1.640029", FPS: 23.976},
			{Name: "240p", URI: "v/240p/index.m3u8", Width: 426, Height: 240, BandwidthBps: 660_000, AverageBandwidth: 531_000, Codecs: "avc1.640015", FPS: 23.976},
		},
	})

	for _, want := range []string{
		"#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-INDEPENDENT-SEGMENTS\n",
		`#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio",NAME="Дубляж (AniLibria)",LANGUAGE="ru",DEFAULT=YES,AUTOSELECT=YES,CHANNELS="2",URI="a/ru_dub/index.m3u8"`,
		`#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio",NAME="Оригинал (JA)",LANGUAGE="ja",DEFAULT=NO,AUTOSELECT=YES,CHANNELS="2",URI="a/ja_orig/index.m3u8"`,
		`#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID="subs",NAME="English (Signs)",LANGUAGE="en",DEFAULT=NO,AUTOSELECT=YES,FORCED=YES,URI="subs/en_signs/index.m3u8"`,
		`BANDWIDTH=660000,AVERAGE-BANDWIDTH=531000,RESOLUTION=426x240,FRAME-RATE=23.976,CODECS="avc1.640015,mp4a.40.2",AUDIO="audio",SUBTITLES="subs",CLOSED-CAPTIONS=NONE`,
		"v/240p/index.m3u8",
		`BANDWIDTH=6250000,AVERAGE-BANDWIDTH=5160000,RESOLUTION=1920x1080,FRAME-RATE=23.976,CODECS="avc1.640029,mp4a.40.2",AUDIO="audio",SUBTITLES="subs",CLOSED-CAPTIONS=NONE`,
		"v/1080p/index.m3u8",
	} {
		if !strings.Contains(m3u8, want) {
			t.Errorf("master.m3u8 missing %q\n%s", want, m3u8)
		}
	}

	if strings.Contains(m3u8, "ass_only") {
		t.Errorf("subtitle without HLS URI must not appear in master.m3u8:\n%s", m3u8)
	}

	// Verify 240p appears strictly BEFORE 1080p (BANDWIDTH ascending).
	pos240 := strings.Index(m3u8, "v/240p/index.m3u8")
	pos1080 := strings.Index(m3u8, "v/1080p/index.m3u8")
	if pos240 < 0 || pos1080 < 0 || pos240 >= pos1080 {
		t.Errorf("variants not sorted by BANDWIDTH ascending (240p=%d, 1080p=%d)", pos240, pos1080)
	}
}

func TestParseMediaPlaylist(t *testing.T) {
	plText := `#EXTM3U
#EXT-X-VERSION:7
#EXT-X-TARGETDURATION:5
#EXT-X-MEDIA-SEQUENCE:0
#EXT-X-PLAYLIST-TYPE:VOD
#EXT-X-INDEPENDENT-SEGMENTS
#EXT-X-MAP:URI="init.mp4"
#EXTINF:4.004000,
seg_00000.m4s
#EXTINF:2.586000,
seg_00001.m4s
#EXT-X-ENDLIST
`
	info, err := ParseMediaPlaylist(plText)
	if err != nil {
		t.Fatalf("ParseMediaPlaylist: %v", err)
	}
	if info.Version != 7 || !info.HasMap || info.InitURI != "init.mp4" || !info.HasEndlist || len(info.Segments) != 2 {
		t.Fatalf("unexpected playlist info: %+v", info)
	}
	if info.Segments[0].URI != "seg_00000.m4s" || info.Segments[1].DurationSec != 2.586 {
		t.Errorf("unexpected segments: %+v", info.Segments)
	}
}
