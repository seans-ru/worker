// Package media classifies torrent files into video / audio / subtitle / font / image / other
// and parses series episode numbers (including anime naming) and dubbing/subtitle hints.
package media

import (
	"math"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type FileKind string

const (
	KindVideo    FileKind = "video"
	KindAudio    FileKind = "audio"
	KindSubtitle FileKind = "subtitle"
	KindFont     FileKind = "font"
	KindImage    FileKind = "image"
	KindOther    FileKind = "other"
)

// TrackLanguage / TrackFlags describe external audio, subtitle, or embedded multi-audio naming.
type TrackLanguage string

const (
	LangUnknown TrackLanguage = ""
	LangRu      TrackLanguage = "ru"
	LangEn      TrackLanguage = "en"
	LangUk      TrackLanguage = "uk"
	LangDe      TrackLanguage = "de"
	LangFr      TrackLanguage = "fr"
	LangEs      TrackLanguage = "es"
	LangIt      TrackLanguage = "it"
	LangJa      TrackLanguage = "ja"
	LangKo      TrackLanguage = "ko"
	LangZh      TrackLanguage = "zh"
)

const (
	FlagDub       = "dub"        // дубляж / DUB / Dubbed
	FlagVoice     = "voice"      // многоголосый / VO / Voice-over
	FlagOneVoice  = "one_voice"  // одноголосый
	FlagOriginal  = "original"   // оригинал / ORIG / Original
	FlagSubbed    = "sub"        // субтитры-оригинал
	FlagDualAudio = "dual_audio" // Multi / Dual / 2xRus
	FlagStudioDub = "studio_dub" // AniLibria, Studio Band, LostFilm, ...
	FlagSecondary = "secondary"  // sample / trailer / extras / 1129381 / ...
)

var (
	videoExt = map[string]bool{
		".mkv": true, ".mp4": true, ".m4v": true, ".avi": true,
		".mov": true, ".ts": true, ".m2ts": true, ".webm": true, ".wmv": true, ".mpg": true, ".mpeg": true,
	}
	audioExt = map[string]bool{
		".ac3": true, ".eac3": true, ".dts": true, ".m4a": true, ".aac": true,
		".flac": true, ".wav": true, ".mka": true, ".opus": true, ".mp3": true,
	}
	subExt = map[string]bool{
		".srt": true, ".ass": true, ".ssa": true, ".sub": true, ".vtt": true,
		".idx": true, ".sup": true, ".smi": true,
	}
	fontExt = map[string]bool{
		".ttf": true, ".otf": true, ".ttc": true, ".woff": true, ".woff2": true,
	}
	imageExt = map[string]bool{
		".jpg": true, ".jpeg": true, ".png": true, ".webp": true, ".bmp": true,
	}

	reSxxExx        = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])s(\d{1,2})\s*e(\d{1,3})(?:\s*[-–]\s*e?(\d{1,3}))?`)
	reNxNN          = regexp.MustCompile(`(?:^|[^\d])(\d{1,2})x(\d{2,3})(?:[^\d]|$)`)
	reEpOnly        = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:ep?|episode|серия|серия\.|сер\.?)(?:\s|._-)*(\d{1,3})(?:\s*[-–]\s*(\d{1,3}))?(?:\.(\d{1,2}))?(?:v(\d))?(?:[^\d]|$)`)
	reAnimeDashEp   = regexp.MustCompile(`(?:^|\s)-\s*(\d{1,3})(?:\.(\d{1,2}))?(?:v(\d))?(?:(?:\s*[-–+]\s*(\d{1,3}))?(?:\s*(?:END|Final|TV|BD|OVA|ONA|SP|\[|\(|$)|[\s._]+))`)
	reBracketEp     = regexp.MustCompile(`\[(?:(EP?|EPISODE|С)\s*)?(\d{1,3})(?:\.(\d{1,2}))?(?:\s*v(\d))?\]`)
	reBareLeadingEp = regexp.MustCompile(`^(?:\[[^\]]+\]\s*)?(\d{1,3})(?:\.(\d{1,2}))?(?:v(\d))?(?:(?:\s*[-–+]\s*(\d{1,3}))?(?:\s*(?:END|Final|\[|\(|-\s*\S|$)|\s+))`)
	reSeasonWord    = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:season|сезон)\s*(\d{1,2})(?:[^\d]|$)`)
	reSeasonFolder  = regexp.MustCompile(`(?i)^(?:season|сезон|s)[\s._-]*(\d{1,2})(?:\b|$)`)
	reYear          = regexp.MustCompile(`\b((?:19|20)\d{2})\b`)
	reLeadingGroup  = regexp.MustCompile(`^\[([^\]]+)\]`)

	reLangToken     = regexp.MustCompile(`(?i)(?:^|[._\-\[\] ])(russian|rus|ru|english|eng|en|ukrainian|ukr|ua|uk|german|ger|deu|de|french|fre|fra|fr|spanish|spa|es|italian|ita|it|japanese|jpn|ja|korean|kor|ko|chinese|chi|zho|zh|chn)(?:[._\-\[\] ]|$)`)
	reSecondaryTok  = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\]()]+)(?:sample|samples|trailer|trailers|teaser|teasers|bonus|promo|menu|menus|ncop\d*|nced\d*|1129381|сэмпл|трейлер|тизер|промо|реклама)(?:[\s._\-\[\]()]+|$)`)
	reArtworkBase   = regexp.MustCompile(`(?i)^(?:poster|cover|folder|fanart|backdrop|banner|thumb|thumbnail|keyart|clearlogo|logo)(?:[\s._\-0-9].*)?$`)
	reSeasonArtBase = regexp.MustCompile(`(?i)^(?:season|сезон|s)[\s._-]*(\d{1,2})(?:[\s._\-]*(poster|cover|folder|fanart|backdrop|banner))?$`)
)

var secondaryFolders = map[string]bool{
	"sample": true, "samples": true, "trailer": true, "trailers": true,
	"teaser": true, "teasers": true, "bonus": true, "bonuses": true,
	"extra": true, "extras": true, "promo": true, "promos": true,
	"menu": true, "menus": true, "ncop": true, "nced": true,
	"ncop&nced": true, "creditless": true, "1129381": true,
	"реклама": true, "сэмпл": true, "сэмплы": true,
	"трейлер": true, "трейлеры": true, "тизер": true, "тизеры": true,
	"бонус": true, "бонусы": true, "промо": true,
	"дополнительно": true, "доп. материалы": true,
	"featurettes": true, "interviews": true, "bts": true, "deleted scenes": true,
}

var audioContainerFolders = map[string]bool{
	"voices": true, "voice": true, "voiceover": true, "dubs": true, "dub": true,
	"audio": true, "sound": true, "озвучка": true, "озвучки": true, "звук": true, "дорожки": true,
}

var subContainerFolders = map[string]bool{
	"subs": true, "sub": true, "subtitles": true, "subtitle": true,
	"сабы": true, "субтитры": true, "субтитры и озвучка": false,
}

var fontContainerFolders = map[string]bool{
	"fonts": true, "font": true, "шрифты": true,
}

var artworkContainerFolders = map[string]bool{
	"artwork": true, "art": true, "posters": true, "poster": true,
	"images": true, "covers": true, "fanart": true,
}

var nonEpisodeBracketTags = map[string]bool{
	"264": true, "265": true, "480": true, "576": true, "720": true,
}

// FileMeta is the classification of a single torrent path.
type FileMeta struct {
	Path   string
	Name   string // base name
	Folder string // normalized parent directory path
	Ext    string
	Kind   FileKind
	Size   int64
	Index  int

	// Series / Movie
	Season         int
	Episode        int
	EpisodeSub     int // fractional hundredths (e.g. 50 for 01.5)
	EpisodeEnd     int // multi-episode end; 0 if single
	EpisodeVersion int // re-release version (e.g. 2 for 01v2)
	EpisodeRaw     string
	IsSeries       bool
	IsMovie        bool
	MovieYear      int

	// Audio / Subtitle / Artwork / Secondary metadata
	Language     TrackLanguage
	Flags        []string
	Studio       string
	TrackName    string
	SubKind      string // full | signs | forced | sdh
	ReleaseGroup string
	ArtworkRole  string // poster | cover | folder | fanart | backdrop | banner | season
	IsSecondary  bool
}

// EpisodeKey groups files belonging to the same episode (or movie).
type EpisodeKey struct {
	Season     int
	Episode    int // start episode; 0 for movie
	EpisodeSub int // fractional episode part (0 for integer episodes, 50 for .5)
	MovieYear  int
}

// EpisodeGroup is one playable item (episode or movie) with its assets.
type EpisodeGroup struct {
	Key EpisodeKey

	// Primary is the preferred video file (largest non-secondary video for that episode).
	Primary *FileMeta
	// Videos are all video files for that episode (including secondary if matched).
	Videos []*FileMeta
	// AltVideos are alternative non-secondary video files of the same episode
	// (e.g. a second .mkv cut/dubbing kept for extra audio extraction when duration matches).
	AltVideos []*FileMeta
	// ExternalAudio are separate audio files (ac3/m4a/flac/...) for that item.
	ExternalAudio []*FileMeta
	// Subtitles are external subtitle files.
	Subtitles []*FileMeta
	// Fonts are external font files associated with this episode/group.
	Fonts []*FileMeta
	// Artwork are detected poster/cover/fanart/season image files for this item.
	Artwork []*FileMeta
}

// MediaCatalog is the parsed view of a torrent's file list.
type MediaCatalog struct {
	Files     []*FileMeta
	Groups    []*EpisodeGroup
	Unknown   []*FileMeta
	Artwork   []*FileMeta
	Fonts     []*FileMeta
	Secondary []*FileMeta

	// filtered is true when task file_paths restricted the selection.
	filtered bool
	// matched maps file Index -> selected when filtered (all kinds, incl. other).
	matched map[int]bool
}

// ParsePath classifies a single torrent-relative path.
func ParsePath(p string, size int64, index int) *FileMeta {
	p = strings.ReplaceAll(p, "\\", "/")
	base := path.Base(p)
	dir := path.Dir(p)
	if dir == "." {
		dir = ""
	}
	ext := strings.ToLower(path.Ext(base))
	stem := strings.TrimSuffix(base, path.Ext(base))

	m := &FileMeta{
		Path:         p,
		Name:         base,
		Folder:       dir,
		Ext:          ext,
		Size:         size,
		Index:        index,
		Kind:         KindOther,
		IsSecondary:  isSecondaryPath(p, stem),
		ReleaseGroup: parseReleaseGroup(stem),
	}

	switch {
	case videoExt[ext]:
		m.Kind = KindVideo
	case audioExt[ext]:
		m.Kind = KindAudio
	case subExt[ext]:
		m.Kind = KindSubtitle
	case fontExt[ext]:
		m.Kind = KindFont
	case imageExt[ext]:
		if role, ok := detectArtworkRole(p, stem); ok {
			m.Kind = KindImage
			m.ArtworkRole = role
		} else {
			return m
		}
	default:
		return m
	}

	// Series / movie detection on base name + folder season hints.
	if s, e, sub, end, ver, raw, ok := parseEpisode(p, stem); ok {
		m.IsSeries = true
		m.Season = s
		m.Episode = e
		m.EpisodeSub = sub
		m.EpisodeEnd = end
		m.EpisodeVersion = ver
		m.EpisodeRaw = raw
	} else if m.Kind == KindImage {
		if s, role, ok := parseSeasonArtworkStem(stem); ok {
			m.Season = s
			m.ArtworkRole = role
		}
	} else if y := parseYear(stem); y > 0 && m.Kind == KindVideo {
		m.IsMovie = true
		m.MovieYear = y
	} else if m.Kind == KindVideo {
		// Video without year/episode — treat as movie-like single item.
		m.IsMovie = true
	}

	m.Language, m.Flags, m.Studio, m.TrackName, m.SubKind = parseLanguageFlagsAndTrack(p, base, m.Kind)
	if m.IsSecondary && !hasFlag(m.Flags, FlagSecondary) {
		m.Flags = append(m.Flags, FlagSecondary)
	}
	return m
}

func parseReleaseGroup(stem string) string {
	if loc := reLeadingGroup.FindStringSubmatch(stem); loc != nil {
		return strings.TrimSpace(loc[1])
	}
	return ""
}

func parseEpisode(fullPath, stem string) (season, episode, sub, end, ver int, raw string, ok bool) {
	seasonHint := parseSeasonFromFolders(fullPath)

	// 1) SxxEyy / SxxEyy-Ezz / SxxEyyEzz
	if loc := reSxxExx.FindStringSubmatch(stem); loc != nil {
		season, _ = strconv.Atoi(loc[1])
		episode, _ = strconv.Atoi(loc[2])
		if loc[3] != "" {
			e := strings.TrimLeft(loc[3], "eE-– ")
			end, _ = strconv.Atoi(e)
			if end < episode {
				end = 0
			}
		}
		if episode == 0 {
			return 0, 0, 0, 0, 0, "", false
		}
		if season == 0 {
			season = 1
		}
		return season, episode, 0, end, 0, loc[0], true
	}

	// 2) 1x02
	if loc := reNxNN.FindStringSubmatch(stem); loc != nil {
		season, _ = strconv.Atoi(loc[1])
		episode, _ = strconv.Atoi(loc[2])
		if episode > 0 {
			if season == 0 {
				season = 1
			}
			return season, episode, 0, 0, 0, loc[1] + "x" + loc[2], true
		}
	}

	// 3) Episode 02 / серия 02 — season from "Season N" folder or default 1
	if loc := reEpOnly.FindStringSubmatch(stem); loc != nil {
		episode, _ = strconv.Atoi(loc[1])
		if episode == 0 {
			return 0, 0, 0, 0, 0, "", false
		}
		sub = parseEpisodeFraction(loc[3])
		ver = parseOptionalInt(loc[4])
		if loc[2] != "" {
			e, _ := strconv.Atoi(loc[2])
			if e > episode {
				end = e
			}
		}
		season = seasonHint
		if season == 0 {
			season = 1
		}
		return season, episode, sub, end, ver, loc[1] + formatFraction(sub), true
	}

	// 4) Anime dash episode: "[Group] Title - 01 [1080p]", "Title - 01v2", "Title - 01.5", "Title - 01-02"
	if loc := reAnimeDashEp.FindStringSubmatch(stem); loc != nil {
		episode, _ = strconv.Atoi(loc[1])
		if episode >= 1 {
			sub = parseEpisodeFraction(loc[2])
			ver = parseOptionalInt(loc[3])
			if loc[4] != "" {
				e, _ := strconv.Atoi(loc[4])
				if e > episode {
					end = e
				}
			}
			season = seasonHint
			if season == 0 {
				season = 1
			}
			return season, episode, sub, end, ver, loc[1] + formatFraction(sub) + formatVersion(ver), true
		}
	}

	// 5) Bracket episode [02] / [01v2] / [01.5] — never matches [1080p] or [2024]
	for _, loc := range reBracketEp.FindAllStringSubmatch(stem, -1) {
		hasPrefix := loc[1] != ""
		tok := loc[2]
		if !hasPrefix && nonEpisodeBracketTags[tok] {
			continue
		}
		episode, _ := strconv.Atoi(tok)
		if episode < 1 || episode > 999 || reYear.MatchString(" "+tok+" ") {
			continue
		}
		sub = parseEpisodeFraction(loc[3])
		ver = parseOptionalInt(loc[4])
		season = seasonHint
		if season == 0 {
			season = 1
		}
		return season, episode, sub, 0, ver, tok + formatFraction(sub) + formatVersion(ver), true
	}

	// 6) Bare leading episode: "01.mkv", "01v2.mkv", "01.5.mkv", "01 - Title.mkv", "01 [1080p].mkv"
	if loc := reBareLeadingEp.FindStringSubmatch(stem); loc != nil {
		episode, _ = strconv.Atoi(loc[1])
		if episode >= 1 {
			sub = parseEpisodeFraction(loc[2])
			ver = parseOptionalInt(loc[3])
			if loc[4] != "" {
				e, _ := strconv.Atoi(loc[4])
				if e > episode {
					end = e
				}
			}
			season = seasonHint
			if season == 0 {
				season = 1
			}
			return season, episode, sub, end, ver, loc[1] + formatFraction(sub) + formatVersion(ver), true
		}
	}

	return 0, 0, 0, 0, 0, "", false
}

func parseEpisodeFraction(s string) int {
	if s == "" {
		return 0
	}
	v, err := strconv.Atoi(s)
	if err != nil || v <= 0 {
		return 0
	}
	switch len(s) {
	case 1:
		return v * 10
	case 2:
		return v
	default:
		return v % 100
	}
}

func parseOptionalInt(s string) int {
	if s == "" {
		return 0
	}
	v, _ := strconv.Atoi(s)
	return v
}

func formatFraction(sub int) string {
	if sub <= 0 {
		return ""
	}
	if sub%10 == 0 {
		return "." + strconv.Itoa(sub/10)
	}
	if sub < 10 {
		return ".0" + strconv.Itoa(sub)
	}
	return "." + strconv.Itoa(sub)
}

func formatVersion(ver int) string {
	if ver <= 0 {
		return ""
	}
	return "v" + strconv.Itoa(ver)
}

func parseSeasonFromFolders(fullPath string) int {
	p := strings.ReplaceAll(fullPath, "\\", "/")
	dir := path.Dir(p)
	if dir == "." || dir == "" {
		return 0
	}
	for _, seg := range strings.Split(dir, "/") {
		if loc := reSeasonFolder.FindStringSubmatch(strings.TrimSpace(seg)); loc != nil {
			s, _ := strconv.Atoi(loc[1])
			if s > 0 {
				return s
			}
		}
	}
	if loc := reSeasonWord.FindStringSubmatch(dir); loc != nil {
		s, _ := strconv.Atoi(loc[1])
		if s > 0 {
			return s
		}
	}
	return 0
}

func isSecondaryPath(fullPath, stem string) bool {
	p := strings.ReplaceAll(fullPath, "\\", "/")
	dir := path.Dir(p)
	if dir != "." && dir != "" {
		for _, seg := range strings.Split(dir, "/") {
			if secondaryFolders[strings.ToLower(strings.TrimSpace(seg))] {
				return true
			}
		}
	}
	return reSecondaryTok.MatchString(stem)
}

func detectArtworkRole(fullPath, stem string) (string, bool) {
	if loc := reSeasonArtBase.FindStringSubmatch(stem); loc != nil {
		role := strings.ToLower(loc[2])
		if role == "" {
			return "season", true
		}
		return role, true
	}
	if reArtworkBase.MatchString(stem) {
		lower := strings.ToLower(stem)
		switch {
		case strings.HasPrefix(lower, "poster"):
			return "poster", true
		case strings.HasPrefix(lower, "cover"):
			return "cover", true
		case strings.HasPrefix(lower, "folder"):
			return "folder", true
		case strings.HasPrefix(lower, "fanart"):
			return "fanart", true
		case strings.HasPrefix(lower, "backdrop"):
			return "backdrop", true
		case strings.HasPrefix(lower, "banner"):
			return "banner", true
		default:
			return "poster", true
		}
	}
	p := strings.ReplaceAll(fullPath, "\\", "/")
	dir := path.Dir(p)
	if dir != "." && dir != "" {
		for _, seg := range strings.Split(dir, "/") {
			if artworkContainerFolders[strings.ToLower(strings.TrimSpace(seg))] {
				return "poster", true
			}
		}
	}
	return "", false
}

func parseSeasonArtworkStem(stem string) (int, string, bool) {
	if loc := reSeasonArtBase.FindStringSubmatch(stem); loc != nil {
		s, err := strconv.Atoi(loc[1])
		if err == nil && s > 0 {
			role := strings.ToLower(loc[2])
			if role == "" {
				role = "season"
			}
			return s, role, true
		}
	}
	return 0, "", false
}

func parseYear(name string) int {
	// Prefer the last year-like token (release year is usually last before quality).
	all := reYear.FindAllStringSubmatch(name, -1)
	if len(all) == 0 {
		return 0
	}
	y, _ := strconv.Atoi(all[len(all)-1][1])
	if y >= 1920 && y <= 2100 {
		return y
	}
	return 0
}

func parseLanguageAndFlags(name string) (TrackLanguage, []string) {
	var flags []string
	lang := LangUnknown
	lower := strings.ToLower(name)

	// Language tokens
	if loc := reLangToken.FindAllStringSubmatch(name, -1); len(loc) > 0 {
		lang = mapLang(loc[len(loc)-1][1])
	}

	// Dubbing / voice markers (RU + EN + CIS anime studios)
	switch {
	case containsAny(lower,
		"дубляж", "dubbed", ".dub.", ".dub ", "_dub", "-dub", "дубл",
		"anilibria", "anidub", "studio band", "студийная банда", "anistar", "ani star",
		"dream cast", "dreamcast", "shiza", "aniplague", "joy", "tushkan", "baibako",
		"newstudio", "new studio", "alexfilm", "amedia", "амедиа", "sunshine", "kurazh", "кураж", "rhs", "red head sound",
	):
		flags = append(flags, FlagDub, FlagStudioDub)
	case containsAny(lower,
		"многоголос", "мнгглс", "многоголосый", "vo.", "voice-over", "voiceover", "vo ", "vo_",
		"лостфилм", "lostfilm", "anifilm", "animedia", "anichkov", "studio kob", "f-dub", "f dub", "cub",
	):
		flags = append(flags, FlagVoice, FlagStudioDub)
	case containsAny(lower, "одноголос", "одноголосый", "закадр"):
		flags = append(flags, FlagOneVoice)
	case containsAny(lower, "original", "оригинал", ".orig.", "org.", "truefrench"):
		flags = append(flags, FlagOriginal)
	}

	if containsAny(lower, "multi", "dual", "2xrus", "2xeng", "rus+eng", "eng+rus", "2aud", "dual.audio") {
		flags = append(flags, FlagDualAudio)
	}
	if isSecondaryPath("", strings.TrimSuffix(lower, path.Ext(lower))) {
		flags = append(flags, FlagSecondary)
	}

	// If name has explicit rus + dub-like studio, mark dub
	if lang == LangRu && (containsAny(lower, "dub", "дубляж", "дубл")) && !hasFlag(flags, FlagDub) {
		flags = append(flags, FlagDub)
	}

	return lang, flags
}

func parseLanguageFlagsAndTrack(fullPath, baseName string, kind FileKind) (lang TrackLanguage, flags []string, studio, trackName, subKind string) {
	stem := strings.TrimSuffix(baseName, path.Ext(baseName))
	lang, flags = parseLanguageAndFlags(baseName)

	// Check parent folders for nested Voices/, Dub/, Subs/, Sub/, Озвучка/AniLibria/, Fonts/.
	p := strings.ReplaceAll(fullPath, "\\", "/")
	dir := path.Dir(p)
	if dir != "." && dir != "" {
		segs := strings.Split(dir, "/")
		var trackParts []string
		inTrackTree := false
		containerDefaultFlag := ""
		hasSpecificFlagInTree := false

		for _, seg := range segs {
			s := strings.TrimSpace(seg)
			if s == "" {
				continue
			}
			sl := strings.ToLower(s)
			if reSeasonFolder.MatchString(sl) {
				continue
			}
			if audioContainerFolders[sl] {
				inTrackTree = true
				switch {
				case strings.Contains(sl, "dub"):
					containerDefaultFlag = FlagDub
				case strings.Contains(sl, "voice") || strings.Contains(sl, "озвучк"):
					containerDefaultFlag = FlagVoice
				}
				continue
			}
			if subContainerFolders[sl] || fontContainerFolders[sl] {
				inTrackTree = true
				continue
			}
			if !inTrackTree {
				continue
			}

			// Inside a nested Voices/Subs/Fonts tree, every subfolder may carry language/flags/studio/track name.
			segLang, segFlags := parseLanguageAndFlags(s)
			if segLang != LangUnknown && (lang == LangUnknown || len(trackParts) > 0) {
				lang = segLang
			}
			for _, f := range segFlags {
				if !hasFlag(flags, f) {
					flags = append(flags, f)
				}
				if f == FlagDub || f == FlagVoice || f == FlagOneVoice || f == FlagOriginal {
					hasSpecificFlagInTree = true
				}
			}

			// Detect studio name from well-known or custom track subfolder.
			if st := detectStudioName(s); st != "" {
				studio = st
				lang = LangRu
			}

			trackParts = append(trackParts, s)
		}

		if inTrackTree && containerDefaultFlag != "" && !hasSpecificFlagInTree && !hasFlag(flags, containerDefaultFlag) {
			flags = append(flags, containerDefaultFlag)
		}
		if len(trackParts) > 0 {
			trackName = strings.Join(trackParts, " ")
		}
	}

	// If filename itself has a well-known studio name, capture studio.
	if studio == "" {
		if st := detectStudioName(stem); st != "" {
			studio = st
		}
	}

	// Subtitles: detect full / signs / forced / sdh hints from filename + folder track name.
	if kind == KindSubtitle {
		combined := strings.ToLower(trackName + " " + stem)
		switch {
		case containsAny(combined, "signs", "надписи", "sign", "songs", "lyrics"):
			subKind = "signs"
		case containsAny(combined, "forced", "форс"):
			subKind = "forced"
		case containsAny(combined, "sdh", "hearing", "hoh"):
			subKind = "sdh"
		case containsAny(combined, "full", "полн"):
			subKind = "full"
		}
		if trackName == "" {
			trackName = cleanSubtitleTrackName(stem)
		}
	} else if kind == KindAudio && trackName == "" {
		if studio != "" {
			trackName = studio
		}
	}

	// Infer Russian language for known Russian CIS studios when inside Voices/Dub/Озвучка.
	if lang == LangUnknown && studio != "" && (hasFlag(flags, FlagStudioDub) || hasFlag(flags, FlagDub) || hasFlag(flags, FlagVoice)) {
		lang = LangRu
	}

	return lang, flags, studio, trackName, subKind
}

func detectStudioName(s string) string {
	lower := strings.ToLower(s)
	studios := []struct {
		match string
		name  string
	}{
		{"anilibria", "AniLibria"},
		{"anidub", "AniDub"},
		{"studio band", "Studio Band"},
		{"студийная банда", "Студийная банда"},
		{"anistar", "AniStar"},
		{"ani star", "AniStar"},
		{"dream cast", "Dream Cast"},
		{"dreamcast", "Dream Cast"},
		{"shiza", "SHIZA Project"},
		{"aniplague", "AniPlague"},
		{"anifilm", "AniFilm"},
		{"animedia", "AniMedia"},
		{"anichkov", "Anichkov"},
		{"studio kob", "Studio KOB"},
		{"lostfilm", "LostFilm"},
		{"лостфильм", "LostFilm"},
		{"amedia", "Amedia"},
		{"амедиа", "Amedia"},
		{"newstudio", "NewStudio"},
		{"new studio", "NewStudio"},
		{"alexfilm", "AlexFilm"},
		{"tushkan", "Tushkan"},
		{"baibako", "BaibaKo"},
		{"kurazh", "Кураж-Бамбей"},
		{"кураж", "Кураж-Бамбей"},
		{"red head sound", "Red Head Sound"},
		{"rhs", "Red Head Sound"},
	}
	for _, st := range studios {
		if strings.Contains(lower, st.match) {
			return st.name
		}
	}
	return ""
}

func cleanSubtitleTrackName(stem string) string {
	cleaned := regexp.MustCompile(`(?i)(?:^|[._\-\[\] ])(?:rus|ru|eng|en|ukr|ua|uk|jpn|ja|ger|de|fre|fr|full|signs|forced|sdh|ass|srt|ssa)(?:[._\-\[\] ]|$)`).ReplaceAllString(stem, " ")
	cleaned = strings.Trim(cleaned, " ._-[]")
	if cleaned == "" {
		return strings.TrimSpace(stem)
	}
	return cleaned
}

func mapLang(tok string) TrackLanguage {
	switch strings.ToLower(tok) {
	case "russian", "rus", "ru":
		return LangRu
	case "english", "eng", "en":
		return LangEn
	case "ukrainian", "ukr", "ua", "uk":
		return LangUk
	case "german", "ger", "deu", "de":
		return LangDe
	case "french", "fre", "fra", "fr":
		return LangFr
	case "spanish", "spa", "es":
		return LangEs
	case "italian", "ita", "it":
		return LangIt
	case "japanese", "jpn", "ja":
		return LangJa
	case "korean", "kor", "ko":
		return LangKo
	case "chinese", "chi", "zho", "zh", "chn":
		return LangZh
	}
	return LangUnknown
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func hasFlag(flags []string, f string) bool {
	for _, x := range flags {
		if x == f {
			return true
		}
	}
	return false
}

// Classify parses all files and groups them into playable episodes/movies.
// primaryFilter is the task file_paths list: empty means full torrent; non-empty
// selects only matching paths (same contract as backend apply_manifest).
func Classify(paths []string, sizes []int64, primaryFilter []string) *MediaCatalog {
	cat := &MediaCatalog{matched: map[int]bool{}}
	filterOn := false
	for _, p := range primaryFilter {
		if p != "" {
			filterOn = true
			break
		}
	}
	cat.filtered = filterOn

	byKey := map[EpisodeKey]*EpisodeGroup{}
	var order []EpisodeKey

	for i, p := range paths {
		var size int64
		if i < len(sizes) {
			size = sizes[i]
		}
		m := ParsePath(p, size, i)
		cat.Files = append(cat.Files, m)

		if !MatchSelected(m.Path, primaryFilter) {
			continue
		}
		cat.matched[m.Index] = true

		if m.IsSecondary {
			cat.Secondary = append(cat.Secondary, m)
		}

		switch m.Kind {
		case KindOther:
			cat.Unknown = append(cat.Unknown, m)
			continue
		case KindImage:
			cat.Artwork = append(cat.Artwork, m)
			if m.IsSeries && m.Episode > 0 {
				key := EpisodeKey{Season: m.Season, Episode: m.Episode, EpisodeSub: m.EpisodeSub}
				g, ok := byKey[key]
				if !ok {
					g = &EpisodeGroup{Key: key}
					byKey[key] = g
					order = append(order, key)
				}
				g.Artwork = append(g.Artwork, m)
			}
			continue
		case KindFont:
			cat.Fonts = append(cat.Fonts, m)
			if m.IsSeries && m.Episode > 0 {
				key := EpisodeKey{Season: m.Season, Episode: m.Episode, EpisodeSub: m.EpisodeSub}
				g, ok := byKey[key]
				if ok {
					g.Fonts = append(g.Fonts, m)
				}
			}
			continue
		case KindVideo:
			key := EpisodeKey{
				Season:     m.Season,
				Episode:    m.Episode,
				EpisodeSub: m.EpisodeSub,
				MovieYear:  m.MovieYear,
			}
			if m.IsMovie {
				key.Episode = 0
				key.EpisodeSub = 0
			}
			g, ok := byKey[key]
			if !ok {
				g = &EpisodeGroup{Key: key}
				byKey[key] = g
				order = append(order, key)
			}
			g.Videos = append(g.Videos, m)
			continue
		}

		// Attach audio/subs to the matching episode if we can, else best matching group.
		key := EpisodeKey{
			Season:     m.Season,
			Episode:    m.Episode,
			EpisodeSub: m.EpisodeSub,
			MovieYear:  m.MovieYear,
		}
		if !m.IsSeries {
			key = matchKeyForSidecar(m, byKey, order)
		}
		g, ok := byKey[key]
		if !ok {
			g = &EpisodeGroup{Key: key}
			byKey[key] = g
			order = append(order, key)
		}
		if m.Kind == KindAudio {
			g.ExternalAudio = append(g.ExternalAudio, m)
		} else {
			g.Subtitles = append(g.Subtitles, m)
		}
	}

	// Small-file heuristic for videos: filter files < 8% of median video size (when >= 2 videos).
	newlySecondary := applySmallFileHeuristic(cat.Files)
	for _, f := range newlySecondary {
		if cat.matched[f.Index] {
			cat.Secondary = append(cat.Secondary, f)
		}
	}

	// Attach shared artwork (season-level / show-level / movie-level) and shared fonts to groups.
	attachSharedAssets(cat, byKey, order)

	for _, key := range order {
		g := byKey[key]
		g.Primary = pickPrimaryVideo(g.Videos)
		if g.Primary != nil {
			for _, v := range g.Videos {
				if v.Index == g.Primary.Index || v.IsSecondary {
					continue
				}
				g.AltVideos = append(g.AltVideos, v)
			}
		}
		cat.Groups = append(cat.Groups, g)
	}
	return cat
}

func applySmallFileHeuristic(files []*FileMeta) []*FileMeta {
	var nonSecSizes []int64
	for _, f := range files {
		if f.Kind == KindVideo && !f.IsSecondary && f.Size > 0 {
			nonSecSizes = append(nonSecSizes, f.Size)
		}
	}
	if len(nonSecSizes) < 2 {
		return nil
	}
	sort.Slice(nonSecSizes, func(i, j int) bool { return nonSecSizes[i] < nonSecSizes[j] })
	median := nonSecSizes[len(nonSecSizes)/2]
	if median <= 0 {
		return nil
	}
	threshold := int64(math.Floor(float64(median) * 0.08))
	if threshold <= 0 {
		return nil
	}
	var flagged []*FileMeta
	for _, f := range files {
		if f.Kind == KindVideo && !f.IsSecondary && f.Size > 0 && f.Size < threshold {
			f.IsSecondary = true
			if !hasFlag(f.Flags, FlagSecondary) {
				f.Flags = append(f.Flags, FlagSecondary)
			}
			flagged = append(flagged, f)
		}
	}
	return flagged
}

func attachSharedAssets(cat *MediaCatalog, byKey map[EpisodeKey]*EpisodeGroup, order []EpisodeKey) {
	if len(order) == 0 {
		return
	}

	// First pass: attach season-specific artwork to groups of that season.
	var showLevelArt []*FileMeta
	for _, art := range cat.Artwork {
		if art.IsSeries && art.Episode > 0 {
			continue // already attached directly to its episode group
		}
		if art.Season > 0 {
			for _, key := range order {
				if key.Season != art.Season {
					continue
				}
				g := byKey[key]
				if !hasFileIndex(g.Artwork, art.Index) {
					g.Artwork = append(g.Artwork, art)
				}
			}
			continue
		}
		showLevelArt = append(showLevelArt, art)
	}

	// Second pass: attach show-level artwork to groups that don't already have a primary non-season poster.
	if len(showLevelArt) > 0 {
		for _, key := range order {
			g := byKey[key]
			hasNonSeasonPoster := false
			for _, existing := range g.Artwork {
				if existing.ArtworkRole == "poster" || existing.ArtworkRole == "cover" || existing.ArtworkRole == "folder" {
					hasNonSeasonPoster = true
					break
				}
			}
			if hasNonSeasonPoster {
				continue
			}
			for _, art := range showLevelArt {
				if !hasFileIndex(g.Artwork, art.Index) {
					g.Artwork = append(g.Artwork, art)
				}
			}
		}
	}

	// Attach shared fonts (without specific episode number) to groups that have none of their own.
	if len(cat.Fonts) > 0 {
		for _, key := range order {
			g := byKey[key]
			for _, fn := range cat.Fonts {
				if fn.IsSeries && fn.Episode > 0 {
					if key.Season == fn.Season && key.Episode == fn.Episode && key.EpisodeSub == fn.EpisodeSub && !hasFileIndex(g.Fonts, fn.Index) {
						g.Fonts = append(g.Fonts, fn)
					}
					continue
				}
				if !hasFileIndex(g.Fonts, fn.Index) {
					g.Fonts = append(g.Fonts, fn)
				}
			}
		}
	}
}

func hasFileIndex(list []*FileMeta, idx int) bool {
	for _, x := range list {
		if x.Index == idx {
			return true
		}
	}
	return false
}

func matchKeyForSidecar(m *FileMeta, byKey map[EpisodeKey]*EpisodeGroup, order []EpisodeKey) EpisodeKey {
	base := strings.ToLower(m.Name)
	for _, key := range order {
		g := byKey[key]
		if len(g.Videos) == 0 {
			continue
		}
		for _, v := range g.Videos {
			vn := strings.ToLower(v.Name)
			if strings.HasPrefix(base, trimReleaseTags(vn)) || strings.HasPrefix(trimReleaseTags(vn), trimReleaseTags(base)) {
				return key
			}
			if similarStem(trimReleaseTags(base), trimReleaseTags(vn)) {
				return key
			}
		}
	}
	if len(order) > 0 {
		return order[len(order)-1]
	}
	return EpisodeKey{}
}

func trimReleaseTags(s string) string {
	s = strings.ToLower(s)
	for _, tag := range []string{"2160p", "1080p", "720p", "480p", "2160", "1080", "720",
		"web-dl", "webdl", "web", "bluray", "bdrip", "brrip", "hdtv", "remux", "hevc", "h264", "h265", "x264", "x265", "avc", "aac", "ac3", "eac3", "dts", "hdr", "hdr10", "sdr", "10bit", "8bit"} {
		if idx := strings.Index(s, tag); idx > 8 {
			s = s[:idx]
			break
		}
	}
	return strings.Trim(s, " ._-")
}

func similarStem(a, b string) bool {
	if a == b {
		return true
	}
	if len(a) >= 4 && len(b) >= 4 {
		return strings.Contains(a, b) || strings.Contains(b, a)
	}
	return false
}

func pickPrimaryVideo(videos []*FileMeta) *FileMeta {
	if len(videos) == 0 {
		return nil
	}
	// Prefer non-secondary videos first.
	var candidates []*FileMeta
	for _, v := range videos {
		if !v.IsSecondary && !hasFlag(v.Flags, FlagSecondary) {
			candidates = append(candidates, v)
		}
	}
	if len(candidates) == 0 {
		candidates = videos
	}

	best := candidates[0]
	for _, v := range candidates[1:] {
		if v.Size > best.Size {
			best = v
			continue
		}
		// Prefer higher anime episode version (e.g. 01v2 over 01v1) when sizes are comparable.
		if best.EpisodeVersion > 0 && v.EpisodeVersion > best.EpisodeVersion && v.Size*10 >= best.Size*7 {
			best = v
		}
	}
	return best
}

// RankedGroups returns all playable episode groups (non-secondary primary video),
// sorted deterministically by season, episode, fractional part, movie year, and path.
func (c *MediaCatalog) RankedGroups() []*EpisodeGroup {
	var out []*EpisodeGroup
	for _, g := range c.Groups {
		if g == nil || g.Primary == nil || g.Primary.IsSecondary {
			continue
		}
		out = append(out, g)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Key.Season != b.Key.Season {
			return a.Key.Season < b.Key.Season
		}
		if a.Key.Episode != b.Key.Episode {
			return a.Key.Episode < b.Key.Episode
		}
		if a.Key.EpisodeSub != b.Key.EpisodeSub {
			return a.Key.EpisodeSub < b.Key.EpisodeSub
		}
		if a.Key.MovieYear != b.Key.MovieYear {
			return a.Key.MovieYear < b.Key.MovieYear
		}
		return a.Primary.Path < b.Primary.Path
	})
	return out
}

func normalizePath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	p = strings.TrimPrefix(p, "/")
	return p
}

// HasPathFilter reports whether the task file_paths list is a real selection
// (non-empty after dropping blank entries). False means full torrent.
func HasPathFilter(selected []string) bool {
	for _, s := range selected {
		if s != "" {
			return true
		}
	}
	return false
}

// MatchSelected reports whether a torrent path is selected by task file_paths.
// Empty (or blank-only) selected means the full torrent. Non-empty uses the
// same tolerant match as backend apply_manifest: equal after normalizing
// separators, or /-suffix on either side (so "ep01.mkv" matches
// "Show/Season 1/ep01.mkv" and vice versa).
func MatchSelected(p string, selected []string) bool {
	p = normalizePath(p)
	matchedAny := false
	for _, s := range selected {
		s = normalizePath(s)
		if s == "" {
			continue
		}
		matchedAny = true
		if p == s || strings.HasSuffix(p, "/"+s) || strings.HasSuffix(s, "/"+p) {
			return true
		}
	}
	// Blank-only / empty list means full torrent.
	return !matchedAny
}

// SelectDownloadPriorities returns torrent file indices to enable (priority>0).
// Primary videos first, then alternative non-secondary videos, external audio,
// subtitles, and fonts; samples/trailers skipped unless explicitly requested.
// When task file_paths filtered the catalog, only matched files are selected
// (any kind) so download/upload stays limited to the request.
func (c *MediaCatalog) SelectDownloadPriorities(includeAll bool) (selected []int, primary []int) {
	if c.filtered {
		for _, f := range c.Files {
			if c.matched[f.Index] {
				selected = append(selected, f.Index)
			}
		}
		var vids []*FileMeta
		for _, f := range c.Files {
			if c.matched[f.Index] && f.Kind == KindVideo {
				vids = append(vids, f)
			}
		}
		if p := pickPrimaryVideo(vids); p != nil {
			primary = append(primary, p.Index)
		}
		return selected, primary
	}
	seen := map[int]bool{}
	add := func(idx int) {
		if !seen[idx] {
			seen[idx] = true
			selected = append(selected, idx)
		}
	}
	for _, g := range c.Groups {
		if g.Primary != nil {
			primary = append(primary, g.Primary.Index)
			add(g.Primary.Index)
		}
		for _, v := range g.AltVideos {
			if v.IsSecondary {
				continue
			}
			add(v.Index)
		}
		for _, a := range g.ExternalAudio {
			add(a.Index)
		}
		for _, s := range g.Subtitles {
			add(s.Index)
		}
		for _, fn := range g.Fonts {
			add(fn.Index)
		}
	}
	if includeAll {
		for _, art := range c.Artwork {
			add(art.Index)
		}
		for _, f := range c.Files {
			if f.Kind == KindOther && !f.IsSecondary {
				add(f.Index)
			}
		}
	}
	return selected, primary
}

// FirstPlayable returns the first group that has a primary video (stream target).
func (c *MediaCatalog) FirstPlayable() *EpisodeGroup {
	for _, g := range c.Groups {
		if g.Primary != nil && !g.Primary.IsSecondary {
			return g
		}
	}
	return nil
}

// qBittorrent WebAPI file priority levels (torrents/filePrio).
const (
	FilePrioSkip    = 0 // do not download
	FilePrioNormal  = 1
	FilePrioHigh    = 6
	FilePrioMaximal = 7
)

// DownloadPriorities maps file index -> qBittorrent file priority:
// first ranked group -> maximal (critical), second -> high, every other
// selected file -> normal, unselected files -> skip. Sidecars (external
// audio, subtitles) inherit their group's level.
//
// When the backend starts sending per-file priorities in the claim, merge
// them here and keep this heuristic only as the fallback.
func (c *MediaCatalog) DownloadPriorities() map[int]int {
	selected, _ := c.SelectDownloadPriorities(false)
	prio := make(map[int]int, len(c.Files))
	for _, f := range c.Files {
		prio[f.Index] = FilePrioSkip
	}
	sel := make(map[int]bool, len(selected))
	for _, idx := range selected {
		sel[idx] = true
	}
	// Ranks count only groups that actually contribute selected files, so the
	// first downloaded episode is critical even when earlier episodes were
	// filtered out by task file_paths.
	rank := -1
	for _, g := range c.RankedGroups() {
		idxs := groupFileIndices(g)
		contributes := false
		for _, idx := range idxs {
			if sel[idx] {
				contributes = true
				break
			}
		}
		if !contributes {
			continue
		}
		rank++
		level := GroupLevel(rank)
		for _, idx := range idxs {
			if sel[idx] {
				prio[idx] = level
			}
		}
	}
	// Selected files not attached to a ranked group stay normal.
	for _, idx := range selected {
		if prio[idx] == FilePrioSkip {
			prio[idx] = FilePrioNormal
		}
	}
	return prio
}

// GroupLevel returns the download/upload priority level of the ranked group
// (0 = critical, 1 = high, >=2 = normal) for a group at the given rank.
func GroupLevel(rank int) int {
	switch rank {
	case 0:
		return FilePrioMaximal
	case 1:
		return FilePrioHigh
	default:
		return FilePrioNormal
	}
}

func groupFileIndices(g *EpisodeGroup) []int {
	out := make([]int, 0, len(g.Videos)+len(g.ExternalAudio)+len(g.Subtitles))
	for _, v := range g.Videos {
		out = append(out, v.Index)
	}
	for _, a := range g.ExternalAudio {
		out = append(out, a.Index)
	}
	for _, s := range g.Subtitles {
		out = append(out, s.Index)
	}
	return out
}
