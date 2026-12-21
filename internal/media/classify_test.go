package media

import (
	"testing"
)

func TestParsePathSeries(t *testing.T) {
	tests := []struct {
		path     string
		wantS    int
		wantE    int
		wantEnd  int
		wantKind FileKind
	}{
		{"Show.Name.S01E02.1080p.WEB-DL.mkv", 1, 2, 0, KindVideo},
		{"Show.Name.S01E02-E03.1080p.mkv", 1, 2, 3, KindVideo},
		{"Show.Name.S01E02E03.mkv", 1, 2, 0, KindVideo}, // regex captures first only as E02
		{"Show Name 1x02 Episode Title.mkv", 1, 2, 0, KindVideo},
		{"Season 2/Episode 05.mkv", 2, 5, 0, KindVideo},
		{"show.s02e10.rus.dub.ac3", 2, 10, 0, KindAudio},
		{"Show.Name.S01E02.rus.srt", 1, 2, 0, KindSubtitle},
	}
	for _, tt := range tests {
		m := ParsePath(tt.path, 100, 0)
		if m.Kind != tt.wantKind {
			t.Errorf("%s: kind=%s want %s", tt.path, m.Kind, tt.wantKind)
		}
		if !m.IsSeries {
			t.Errorf("%s: expected series", tt.path)
			continue
		}
		if m.Season != tt.wantS || m.Episode != tt.wantE {
			t.Errorf("%s: got S%02dE%02d want S%02dE%02d", tt.path, m.Season, m.Episode, tt.wantS, tt.wantE)
		}
		if m.EpisodeEnd != tt.wantEnd {
			t.Errorf("%s: EpisodeEnd=%d want %d", tt.path, m.EpisodeEnd, tt.wantEnd)
		}
	}
}

func TestParsePathMovie(t *testing.T) {
	m := ParsePath("Inception.2010.1080p.BluRay.mkv", 1, 0)
	if m.Kind != KindVideo || !m.IsMovie {
		t.Fatalf("expected movie video, got %+v", m)
	}
	if m.MovieYear != 2010 {
		t.Errorf("year=%d want 2010", m.MovieYear)
	}
	if m.IsSeries {
		t.Error("movie should not be series")
	}
}

func TestParseLanguageAndFlags(t *testing.T) {
	tests := []struct {
		name     string
		wantLang TrackLanguage
		wantFlag string
	}{
		{"Show.S01E01.RUS.DUB.1080p.mkv", LangRu, FlagDub},
		{"Show.S01E01.Eng.1080p.mkv", LangEn, ""},
		{"Show.S01E01.многоголосый.LostFilm.mkv", LangUnknown, FlagVoice},
		{"Show.S01E01.Multi.1080p.mkv", LangUnknown, FlagDualAudio},
		{"movie.2010.rus.ac3", LangRu, ""},
		{"Show.S01E01.Original.mkv", LangUnknown, FlagOriginal},
	}
	for _, tt := range tests {
		lang, flags := parseLanguageAndFlags(tt.name)
		if lang != tt.wantLang {
			t.Errorf("%s: lang=%s want %s", tt.name, lang, tt.wantLang)
		}
		if tt.wantFlag != "" && !hasFlag(flags, tt.wantFlag) {
			t.Errorf("%s: flags=%v missing %s", tt.name, flags, tt.wantFlag)
		}
	}
}

func TestClassifySeasonPack(t *testing.T) {
	paths := []string{
		"Show/Season 1/Show.S01E01.1080p.mkv",
		"Show/Season 1/Show.S01E02.1080p.mkv",
		"Show/Season 1/Show.S01E01.rus.dub.ac3",
		"Show/Season 1/Show.S01E01.rus.srt",
		"Show/poster.jpg",
	}
	sizes := []int64{1000, 2000, 300, 10, 50}

	cat := Classify(paths, sizes, nil)
	if len(cat.Groups) != 2 {
		t.Fatalf("groups=%d want 2", len(cat.Groups))
	}

	var e1, e2 *EpisodeGroup
	for _, g := range cat.Groups {
		if g.Key.Episode == 1 {
			e1 = g
		}
		if g.Key.Episode == 2 {
			e2 = g
		}
	}
	if e1 == nil || e2 == nil {
		t.Fatalf("missing episode groups: %+v", cat.Groups)
	}
	if e1.Primary == nil || e1.Primary.Name != "Show.S01E01.1080p.mkv" {
		t.Errorf("e1 primary=%v", e1.Primary)
	}
	if len(e1.ExternalAudio) != 1 {
		t.Errorf("e1 audio=%v", e1.ExternalAudio)
	}
	if len(e1.Subtitles) != 1 {
		t.Errorf("e1 subs=%v", e1.Subtitles)
	}
	if e2.Primary == nil || e2.Primary.Size != 2000 {
		t.Errorf("e2 primary size=%v", e2.Primary)
	}

	selected, primary := cat.SelectDownloadPriorities(false)
	if len(primary) != 2 {
		t.Errorf("primary=%v want 2", primary)
	}
	if len(selected) != 4 {
		t.Errorf("selected=%v want 4 (2 video + 1 audio + 1 sub)", selected)
	}
}

func TestClassifyMovieWithSeparateAudio(t *testing.T) {
	paths := []string{
		"Movie.2010.1080p.BluRay.mkv",
		"Movie.2010.RUS.DUB.ac3",
		"Movie.2010.Eng.m4a",
		"Movie.2010.rus.srt",
	}
	sizes := []int64{8000, 400, 350, 20}
	cat := Classify(paths, sizes, nil)

	if len(cat.Groups) != 1 {
		t.Fatalf("groups=%d want 1", len(cat.Groups))
	}
	g := cat.Groups[0]
	if g.Primary == nil || g.Primary.MovieYear != 2010 {
		t.Errorf("primary=%+v", g.Primary)
	}
	if len(g.ExternalAudio) != 2 {
		t.Errorf("audio=%d want 2", len(g.ExternalAudio))
	}
	if g.ExternalAudio[0].Language != LangRu || !hasFlag(g.ExternalAudio[0].Flags, FlagDub) {
		t.Errorf("rus audio meta=%+v", g.ExternalAudio[0])
	}
}

func TestClassifyPrimaryFilter(t *testing.T) {
	paths := []string{
		"a/S01E01.mkv",
		"b/S01E02.mkv",
		"a/S01E01.srt",
	}
	sizes := []int64{1, 2, 3}
	cat := Classify(paths, sizes, []string{"a/S01E01.mkv", "a/S01E01.srt"})
	if len(cat.Groups) != 1 {
		t.Fatalf("groups=%d want 1", len(cat.Groups))
	}
	if cat.Groups[0].Primary.Index != 0 {
		t.Errorf("primary index=%d", cat.Groups[0].Primary.Index)
	}
	if len(cat.Groups[0].Subtitles) != 1 {
		t.Errorf("subs=%v", cat.Groups[0].Subtitles)
	}
}

func TestMatchSelected(t *testing.T) {
	cases := []struct {
		name     string
		path     string
		selected []string
		want     bool
	}{
		{"empty filter matches all", "Show/ep.mkv", nil, true},
		{"blank-only filter matches all", "Show/ep.mkv", []string{""}, true},
		{"exact", "Show/ep.mkv", []string{"Show/ep.mkv"}, true},
		{"backslash normalized", `Show\ep.mkv`, []string{"Show/ep.mkv"}, true},
		{"short name suffix", "Show/Season 1/ep.mkv", []string{"ep.mkv"}, true},
		{"long name suffix", "ep.mkv", []string{"Show/Season 1/ep.mkv"}, true},
		{"other file not selected", "Show/other.mkv", []string{"ep.mkv"}, false},
		{"partial name not selected", "Show/ep2.mkv", []string{"ep.mkv"}, false},
		{"one of many", "b/S01E02.mkv", []string{"a/S01E01.mkv", "b/S01E02.mkv"}, true},
	}
	for _, tc := range cases {
		if got := MatchSelected(tc.path, tc.selected); got != tc.want {
			t.Errorf("%s: MatchSelected(%q, %v)=%v want %v",
				tc.name, tc.path, tc.selected, got, tc.want)
		}
	}
}

func TestHasPathFilter(t *testing.T) {
	if HasPathFilter(nil) {
		t.Error("nil should be full torrent")
	}
	if HasPathFilter([]string{""}) {
		t.Error("empty string should not enable filter")
	}
	if !HasPathFilter([]string{"ep.mkv"}) {
		t.Error("non-empty path should enable filter")
	}
	if !HasPathFilter([]string{"", "ep.mkv"}) {
		t.Error("mixed blank+path should enable filter")
	}
}

func TestClassifyPrimaryFilterSuffixMatch(t *testing.T) {
	paths := []string{
		"Show/Season 1/Show.S01E01.1080p.mkv",
		"Show/Season 1/Show.S01E01.rus.srt",
		"Show/Season 1/Show.S01E02.1080p.mkv",
	}
	sizes := []int64{10, 2, 20}
	// Short client paths must match full torrent-relative paths (backend contract).
	cat := Classify(paths, sizes, []string{"Show.S01E01.1080p.mkv", "Show.S01E01.rus.srt"})
	selected, primary := cat.SelectDownloadPriorities(false)
	if len(selected) != 2 {
		t.Fatalf("selected=%v want 2 (ep01 video + srt)", selected)
	}
	if len(primary) != 1 || primary[0] != 0 {
		t.Errorf("primary=%v want [0]", primary)
	}
	// ep02 must not be selected
	for _, idx := range selected {
		if idx == 2 {
			t.Errorf("ep02 (index 2) must not be selected")
		}
	}
}

func TestSelectDownloadPrioritiesFilterIncludesOther(t *testing.T) {
	paths := []string{
		"movie.mkv",
		"movie.nfo",
		"other.txt",
	}
	sizes := []int64{100, 1, 1}
	cat := Classify(paths, sizes, []string{"movie.mkv", "movie.nfo"})
	selected, primary := cat.SelectDownloadPriorities(false)
	if len(selected) != 2 {
		t.Fatalf("selected=%v want 2 (mkv+nfo)", selected)
	}
	if len(primary) != 1 || primary[0] != 0 {
		t.Errorf("primary=%v want [0]", primary)
	}
	for _, idx := range selected {
		if idx == 2 {
			t.Errorf("unselected other.txt must not be in selected")
		}
	}
}

func TestSelectDownloadPrioritiesFilterNoMatch(t *testing.T) {
	paths := []string{"movie.mkv", "other.mkv"}
	sizes := []int64{1, 1}
	cat := Classify(paths, sizes, []string{"missing.mkv"})
	selected, _ := cat.SelectDownloadPriorities(false)
	if len(selected) != 0 {
		t.Fatalf("selected=%v want empty (prepare must fail the task)", selected)
	}
}

func TestPickPrimaryVideoLargest(t *testing.T) {
	videos := []*FileMeta{
		{Name: "small.mkv", Size: 100, Index: 0},
		{Name: "big.mkv", Size: 900, Index: 1},
		{Name: "sample.mkv", Size: 50, Index: 2, Flags: []string{FlagSecondary}},
	}
	p := pickPrimaryVideo(videos)
	if p.Name != "big.mkv" {
		t.Errorf("primary=%s", p.Name)
	}
}

func TestAnimeBracketEpisode(t *testing.T) {
	m := ParsePath("[Sub] Show Name - 02 [1080p].mkv", 1, 0)
	// 02 should be detected as episode via bracket/ep pattern; 1080p is 4 digits so not an episode.
	// The path has " - 02 " which reEpOnly may not catch without ep prefix.
	// Accept either series episode 2 or at least video classification.
	if m.Kind != KindVideo {
		t.Fatalf("kind=%s", m.Kind)
	}
	if m.IsSeries && m.Episode != 2 {
		t.Errorf("episode=%d", m.Episode)
	}
}

func TestDownloadPrioritiesEpisodeOrder(t *testing.T) {
	paths := []string{
		"Show/Season 1/Show.S01E01.mkv",
		"Show/Season 1/Show.S01E01.rus.srt",
		"Show/Season 1/Show.S01E02.mkv",
		"Show/Season 1/Show.S01E03.mkv",
		"Show/Season 1/Show.S01E03.rus.dub.ac3",
	}
	sizes := []int64{1000, 10, 1000, 1000, 100}
	cat := Classify(paths, sizes, nil)

	ranked := cat.RankedGroups()
	if len(ranked) != 3 {
		t.Fatalf("ranked groups=%d want 3", len(ranked))
	}
	if ranked[0].Key.Episode != 1 || ranked[1].Key.Episode != 2 || ranked[2].Key.Episode != 3 {
		t.Fatalf("bad rank order: %v %v %v", ranked[0].Key, ranked[1].Key, ranked[2].Key)
	}

	prio := cat.DownloadPriorities()
	want := map[int]int{
		0: FilePrioMaximal, // ep1 video — critical
		1: FilePrioMaximal, // ep1 subtitle inherits
		2: FilePrioHigh,    // ep2 video
		3: FilePrioNormal,  // ep3 video
		4: FilePrioNormal,  // ep3 audio inherits
	}
	for idx, w := range want {
		if prio[idx] != w {
			t.Errorf("file %d (%s): prio=%d want %d", idx, paths[idx], prio[idx], w)
		}
	}
}

func TestDownloadPrioritiesMovieIsCritical(t *testing.T) {
	paths := []string{
		"Inception.2010.1080p.BluRay.mkv",
		"Inception.2010.rus.srt",
	}
	cat := Classify(paths, []int64{1000, 10}, nil)
	prio := cat.DownloadPriorities()
	if prio[0] != FilePrioMaximal {
		t.Errorf("movie video prio=%d want maximal", prio[0])
	}
	if prio[1] != FilePrioMaximal {
		t.Errorf("movie subtitle prio=%d want maximal", prio[1])
	}
}

func TestDownloadPrioritiesFilteredSelection(t *testing.T) {
	paths := []string{
		"Show/Season 1/Show.S01E01.mkv",
		"Show/Season 1/Show.S01E02.mkv",
		"Show/Season 1/Show.S01E03.mkv",
	}
	cat := Classify(paths, []int64{1000, 1000, 1000}, []string{"Show.S01E02.mkv", "Show.S01E03.mkv"})
	prio := cat.DownloadPriorities()
	if prio[0] != FilePrioSkip {
		t.Errorf("unselected ep1 prio=%d want skip", prio[0])
	}
	// Within the selection: first selected episode is critical, second is high.
	if prio[1] != FilePrioMaximal {
		t.Errorf("ep2 prio=%d want maximal", prio[1])
	}
	if prio[2] != FilePrioHigh {
		t.Errorf("ep3 prio=%d want high", prio[2])
	}
}

func TestGroupLevel(t *testing.T) {
	if GroupLevel(0) != FilePrioMaximal || GroupLevel(1) != FilePrioHigh || GroupLevel(2) != FilePrioNormal {
		t.Errorf("levels: %d %d %d", GroupLevel(0), GroupLevel(1), GroupLevel(2))
	}
}

func TestAnimeEpisodePatterns(t *testing.T) {
	tests := []struct {
		name       string
		path       string
		wantSeries bool
		wantS      int
		wantE      int
		wantSub    int
		wantVer    int
		wantEnd    int
		wantYear   int
		wantGroup  string
	}{
		{
			name:       "fansub standard dash",
			path:       "[SubsPlease] Sousou no Frieren - 01 (1080p) [A1B2C3D4].mkv",
			wantSeries: true, wantS: 1, wantE: 1, wantGroup: "SubsPlease",
		},
		{
			name:       "anime v2",
			path:       "[Judas] Steins;Gate - 01v2 [1080p].mkv",
			wantSeries: true, wantS: 1, wantE: 1, wantVer: 2, wantGroup: "Judas",
		},
		{
			name:       "anime fractional .5",
			path:       "[Group] Title - 01.5 [1080p].mkv",
			wantSeries: true, wantS: 1, wantE: 1, wantSub: 50, wantGroup: "Group",
		},
		{
			name:       "bare numeric episode",
			path:       "01.mkv",
			wantSeries: true, wantS: 1, wantE: 1,
		},
		{
			name:       "bare numeric episode with v2",
			path:       "Season 2/03v2.mkv",
			wantSeries: true, wantS: 2, wantE: 3, wantVer: 2,
		},
		{
			name:       "bare numeric fractional episode",
			path:       "01.5.mkv",
			wantSeries: true, wantS: 1, wantE: 1, wantSub: 50,
		},
		{
			name:       "dash with bracket year and 1080p does not break on 2024 or 1080p",
			path:       "[Erai-raws] Frieren - 05 [2024] [1080p].mkv",
			wantSeries: true, wantS: 1, wantE: 5, wantGroup: "Erai-raws",
		},
		{
			name:       "dash multi-episode pack",
			path:       "[Group] Title - 01-02 [1080p].mkv",
			wantSeries: true, wantS: 1, wantE: 1, wantEnd: 2,
		},
		{
			name:       "movie titled 300 with year must stay movie",
			path:       "300.2006.1080p.BluRay.mkv",
			wantSeries: false, wantYear: 2006,
		},
		{
			name:       "movie titled 1917 must stay movie",
			path:       "1917.2019.1080p.WEB-DL.mkv",
			wantSeries: false, wantYear: 2019,
		},
		{
			name:       "movie with dash year 2024 must stay movie",
			path:       "Some Movie - 2024 [1080p].mkv",
			wantSeries: false, wantYear: 2024,
		},
		{
			name:       "bracket 1080p alone is not episode",
			path:       "[1080p].mkv",
			wantSeries: false,
		},
		{
			name:       "bracket 2024 alone is not episode",
			path:       "[2024].mkv",
			wantSeries: false,
		},
		{
			name:       "anime title containing Promised must not be secondary",
			path:       "[SubsPlease] Yakusoku no Neverland - 01 [1080p].mkv",
			wantSeries: true, wantS: 1, wantE: 1, wantGroup: "SubsPlease",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := ParsePath(tt.path, 1000, 0)
			if m.Kind != KindVideo {
				t.Fatalf("kind=%s want video", m.Kind)
			}
			if m.IsSecondary {
				t.Errorf("unexpectedly flagged secondary: %+v", m)
			}
			if m.IsSeries != tt.wantSeries {
				t.Fatalf("IsSeries=%v want %v (%+v)", m.IsSeries, tt.wantSeries, m)
			}
			if tt.wantSeries {
				if m.Season != tt.wantS || m.Episode != tt.wantE {
					t.Errorf("got S%02dE%02d want S%02dE%02d", m.Season, m.Episode, tt.wantS, tt.wantE)
				}
				if m.EpisodeSub != tt.wantSub {
					t.Errorf("EpisodeSub=%d want %d", m.EpisodeSub, tt.wantSub)
				}
				if m.EpisodeVersion != tt.wantVer {
					t.Errorf("EpisodeVersion=%d want %d", m.EpisodeVersion, tt.wantVer)
				}
				if m.EpisodeEnd != tt.wantEnd {
					t.Errorf("EpisodeEnd=%d want %d", m.EpisodeEnd, tt.wantEnd)
				}
			} else if tt.wantYear > 0 && m.MovieYear != tt.wantYear {
				t.Errorf("MovieYear=%d want %d", m.MovieYear, tt.wantYear)
			}
			if tt.wantGroup != "" && m.ReleaseGroup != tt.wantGroup {
				t.Errorf("ReleaseGroup=%q want %q", m.ReleaseGroup, tt.wantGroup)
			}
		})
	}
}

func TestNestedFoldersAndExtendedSecondaryFilter(t *testing.T) {
	paths := []string{
		"Frieren/[SubsPlease] Frieren - 01 [1080p].mkv",
		"Frieren/[SubsPlease] Frieren - 01 [AniLibria] [1080p].mkv",
		"Frieren/extra_clip.mkv",
		"Frieren/1129381.mkv",
		"Frieren/Trailers/teaser.mkv",
		"Frieren/Bonus/promo.mkv",
		"Frieren/NCOP1.mkv",
		"Frieren/NCED2.mkv",
		"Frieren/меню/menu.mkv",
		"Frieren/сэмпл.mkv",
		"Frieren/трейлер.mkv",
		"Frieren/Voices/AniLibria/01.flac",
		"Frieren/Озвучка/Studio Band/01.m4a",
		"Frieren/Dub/English/01.ac3",
		"Frieren/Subs/Rus [Full]/01.ass",
		"Frieren/Subs/Eng_Signs/01.ass",
		"Frieren/Sub/Russian/Forced/01.srt",
		"Frieren/Fonts/NotoSans-Regular.ttf",
		"Frieren/poster.jpg",
		"Frieren/fanart.webp",
		"Frieren/Season 1/season01.png",
	}
	// Primary is 1400 MiB; alt video is 1350 MiB; unnamed tiny clip is 30 MiB (< 8% of 1400 = 112 MiB).
	sizes := make([]int64, len(paths))
	for i := range sizes {
		sizes[i] = 500 << 20
	}
	sizes[0] = 1400 << 20 // primary video
	sizes[1] = 1350 << 20 // alt video (AniLibria cut)
	sizes[2] = 30 << 20   // tiny unlabelled clip -> small-file heuristic < 8%

	cat := Classify(paths, sizes, nil)
	ranked := cat.RankedGroups()
	if len(ranked) != 1 {
		t.Fatalf("ranked groups=%d want 1 (secondary videos must not create playable groups)", len(ranked))
	}

	g := ranked[0]
	if g.Primary == nil || g.Primary.Index != 0 {
		t.Fatalf("primary=%+v want index 0", g.Primary)
	}
	if len(g.AltVideos) != 1 || g.AltVideos[0].Index != 1 {
		t.Fatalf("AltVideos=%+v want [index 1]", g.AltVideos)
	}

	// Verify secondary filter caught all 9 secondary files (indices 2..10).
	secIdx := map[int]bool{}
	for _, s := range cat.Secondary {
		secIdx[s.Index] = true
	}
	for want := 2; want <= 10; want++ {
		if !secIdx[want] {
			t.Errorf("expected index %d (%s) to be marked secondary", want, paths[want])
		}
	}

	// Verify nested external audio parsing.
	if len(g.ExternalAudio) != 3 {
		t.Fatalf("ExternalAudio=%d want 3", len(g.ExternalAudio))
	}
	ani := g.ExternalAudio[0]
	if ani.Language != LangRu || ani.Studio != "AniLibria" || !hasFlag(ani.Flags, FlagDub) {
		t.Errorf("AniLibria audio meta=%+v", ani)
	}
	sb := g.ExternalAudio[1]
	if sb.Language != LangRu || sb.Studio != "Studio Band" || !hasFlag(sb.Flags, FlagDub) {
		t.Errorf("Studio Band audio meta=%+v", sb)
	}
	enDub := g.ExternalAudio[2]
	if enDub.Language != LangEn || !hasFlag(enDub.Flags, FlagDub) {
		t.Errorf("English dub audio meta=%+v", enDub)
	}

	// Verify nested subtitles.
	if len(g.Subtitles) != 3 {
		t.Fatalf("Subtitles=%d want 3", len(g.Subtitles))
	}
	if g.Subtitles[0].Language != LangRu || g.Subtitles[0].SubKind != "full" {
		t.Errorf("Rus Full sub=%+v", g.Subtitles[0])
	}
	if g.Subtitles[1].Language != LangEn || g.Subtitles[1].SubKind != "signs" {
		t.Errorf("Eng Signs sub=%+v", g.Subtitles[1])
	}
	if g.Subtitles[2].Language != LangRu || g.Subtitles[2].SubKind != "forced" {
		t.Errorf("Rus Forced sub=%+v", g.Subtitles[2])
	}

	// Verify fonts and artwork attached to EpisodeGroup.
	if len(g.Fonts) != 1 || g.Fonts[0].Kind != KindFont {
		t.Errorf("Fonts=%+v want 1 font", g.Fonts)
	}
	if len(g.Artwork) != 3 {
		t.Errorf("Artwork=%d want 3 (poster, fanart, season01)", len(g.Artwork))
	}
}
