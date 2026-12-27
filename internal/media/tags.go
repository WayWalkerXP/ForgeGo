package media

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Sorrow446/go-mp4tag"
	"github.com/bogem/id3v2/v2"
	"github.com/go-flac/flacvorbis/v2"
	"github.com/go-flac/go-flac/v2"

	"github.com/waywalkerxp/forgego/internal/identity"
)

const (
	tagSeries        = "SERIES"
	tagSeriesPart    = "SERIES-PART"
	tagSubtitle      = "SUBTITLE"
	tagLanguage      = "LANGUAGE"
	tagAudibleASIN   = "AUDIBLE_ASIN"
	tagAudibleLocale = "AUDIBLE_LOCALE"
	tagNarrator      = "NARRATOR"
)

// Metadata represents normalized book metadata read from or written to audio tags.
type Metadata struct {
	ForgeID       string `json:"forge_id,omitempty"`
	Author        string `json:"author,omitempty"`
	AlbumArtist   string `json:"album_artist,omitempty"`
	Title         string `json:"title,omitempty"`
	Album         string `json:"album,omitempty"`
	Subtitle      string `json:"subtitle,omitempty"`
	Series        string `json:"series,omitempty"`
	SeriesIndex   string `json:"series_index,omitempty"`
	Narrator      string `json:"narrator,omitempty"`
	Year          *int   `json:"year,omitempty"`
	Genre         string `json:"genre,omitempty"`
	Publisher     string `json:"publisher,omitempty"`
	Language      string `json:"language,omitempty"`
	AudibleASIN   string `json:"audible_asin,omitempty"`
	AudibleLocale string `json:"audible_locale,omitempty"`
	Comment       string `json:"comment,omitempty"`
}

// EffectiveTitle returns Album when set, otherwise Title.
func (m Metadata) EffectiveTitle() string {
	if strings.TrimSpace(m.Album) != "" {
		return strings.TrimSpace(m.Album)
	}
	return strings.TrimSpace(m.Title)
}

// EffectiveAuthor returns Author when set, otherwise AlbumArtist.
func (m Metadata) EffectiveAuthor() string {
	if strings.TrimSpace(m.Author) != "" {
		return strings.TrimSpace(m.Author)
	}
	return strings.TrimSpace(m.AlbumArtist)
}

// TagPatch specifies optional field updates. Nil fields are left unchanged;
// non-nil empty strings (or Year pointing to 0) clear the target field.
type TagPatch struct {
	ForgeID     *string
	Author      *string
	AlbumArtist *string
	Title       *string
	Album       *string
	Subtitle    *string
	Series      *string
	SeriesIndex *string
	Narrator    *string
	Year        *int
	Genre       *string
	Publisher   *string
	Language    *string
	AudibleASIN *string
	Comment     *string
}

// ApplyPatch returns a new Metadata with non-nil fields from patch applied.
func ApplyPatch(base Metadata, p TagPatch) Metadata {
	out := base
	if base.Year != nil {
		y := *base.Year
		out.Year = &y
	}
	if p.ForgeID != nil {
		out.ForgeID = strings.TrimSpace(*p.ForgeID)
	}
	if p.Author != nil {
		out.Author = strings.TrimSpace(*p.Author)
	}
	if p.AlbumArtist != nil {
		out.AlbumArtist = strings.TrimSpace(*p.AlbumArtist)
	}
	if p.Title != nil {
		out.Title = strings.TrimSpace(*p.Title)
	}
	if p.Album != nil {
		out.Album = strings.TrimSpace(*p.Album)
	}
	if p.Subtitle != nil {
		out.Subtitle = strings.TrimSpace(*p.Subtitle)
	}
	if p.Series != nil {
		out.Series = strings.TrimSpace(*p.Series)
	}
	if p.SeriesIndex != nil {
		out.SeriesIndex = strings.TrimSpace(*p.SeriesIndex)
	}
	if p.Narrator != nil {
		out.Narrator = strings.TrimSpace(*p.Narrator)
	}
	if p.Year != nil {
		if *p.Year <= 0 {
			out.Year = nil
		} else {
			y := *p.Year
			out.Year = &y
		}
	}
	if p.Genre != nil {
		out.Genre = strings.TrimSpace(*p.Genre)
	}
	if p.Publisher != nil {
		out.Publisher = strings.TrimSpace(*p.Publisher)
	}
	if p.Language != nil {
		out.Language = strings.TrimSpace(*p.Language)
	}
	if p.AudibleASIN != nil {
		out.AudibleASIN = strings.TrimSpace(*p.AudibleASIN)
	}
	if p.Comment != nil {
		out.Comment = strings.TrimSpace(*p.Comment)
	}
	return out
}

// PatchFromMetadata constructs a TagPatch that restores every field to target's values.
func PatchFromMetadata(target Metadata) TagPatch {
	strPtr := func(s string) *string { return &s }
	yearVal := 0
	if target.Year != nil {
		yearVal = *target.Year
	}
	p := TagPatch{
		Author:      strPtr(target.Author),
		AlbumArtist: strPtr(target.AlbumArtist),
		Title:       strPtr(target.Title),
		Album:       strPtr(target.Album),
		Subtitle:    strPtr(target.Subtitle),
		Series:      strPtr(target.Series),
		SeriesIndex: strPtr(target.SeriesIndex),
		Narrator:    strPtr(target.Narrator),
		Year:        &yearVal,
		Genre:       strPtr(target.Genre),
		Publisher:   strPtr(target.Publisher),
		Language:    strPtr(target.Language),
		AudibleASIN: strPtr(target.AudibleASIN),
		Comment:     strPtr(target.Comment),
	}
	if target.ForgeID != "" {
		p.ForgeID = strPtr(target.ForgeID)
	}
	return p
}

// ReadTags reads normalized book metadata from M4B/MP4, MP3, FLAC, OGG/Opus, or AAC files.
func ReadTags(ctx context.Context, path string) (Metadata, error) {
	switch extKind(path) {
	case "mp4":
		return readMP4Tags(ctx, path)
	case "mp3":
		return readMP3Tags(path)
	case "flac":
		return readFLACTags(path)
	case "ogg", "aac":
		return readOGGTags(ctx, path)
	default:
		return Metadata{}, fmt.Errorf("%w: %q", identity.ErrUnsupportedFormat, filepath.Ext(path))
	}
}

// WriteTags applies patch to path using safe copy-verify-rename when safe is true,
// returning before and after metadata snapshots for audit logging and rollback.
func WriteTags(ctx context.Context, path string, patch TagPatch, safe bool) (before Metadata, after Metadata, err error) {
	before, err = ReadTags(ctx, path)
	if err != nil {
		return Metadata{}, Metadata{}, err
	}
	target := ApplyPatch(before, patch)

	switch extKind(path) {
	case "mp4":
		// Rewrite moov.udta.meta.ilst directly in pure Go, shifting BOTH stco and
		// co64 offsets across every trak (audio + QuickTime chapter text tracks)
		// while preserving embedded cover art (covr) and Nero chpl chapters intact.
		err = writeMP4Atoms(path, &target, nil, 0)
	case "mp3":
		err = identity.SafeModifyFile(
			path,
			safe,
			func(p string) error { return writeMP3Tags(p, target) },
			func(p string) error { _, err := readMP3Tags(p); return err },
		)
	case "flac":
		err = identity.SafeModifyFile(
			path,
			safe,
			func(p string) error { return writeFLACTags(p, target) },
			func(p string) error { _, err := readFLACTags(p); return err },
		)
	case "ogg":
		err = writeOGGTags(ctx, path, target)
	default:
		return Metadata{}, Metadata{}, fmt.Errorf("%w: %q", identity.ErrUnsupportedFormat, filepath.Ext(path))
	}
	if err != nil {
		return Metadata{}, Metadata{}, err
	}

	after, err = ReadTags(ctx, path)
	if err != nil {
		return Metadata{}, Metadata{}, fmt.Errorf("re-reading tags after write: %w", err)
	}
	return before, after, nil
}

func extKind(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".m4b", ".m4a", ".mp4":
		return "mp4"
	case ".mp3":
		return "mp3"
	case ".flac":
		return "flac"
	case ".ogg", ".oga", ".opus":
		return "ogg"
	case ".aac":
		return "aac"
	default:
		return ""
	}
}

// --- MP4 / M4B ---

func readMP4Tags(ctx context.Context, path string) (Metadata, error) {
	// Prefer ffprobe when available because it handles 64-bit co64 containers,
	// QuickTime meta/keys custom atoms (written by ffmpeg -movflags use_metadata_tags),
	// and iTunes freeform ---- atoms identically to Audiobookshelf.
	if ffMeta, ffErr := readOGGTags(ctx, path); ffErr == nil {
		// Merge any iTunes custom fields (e.g. Narrator atom) if native mp4tag sees more.
		if nat, natErr := readMP4TagsNative(path); natErr == nil {
			ffMeta = mergeMetadataFallback(ffMeta, nat)
		}
		return ffMeta, nil
	}
	return readMP4TagsNative(path)
}

func mergeMetadataFallback(primary, fallback Metadata) Metadata {
	out := primary
	if out.ForgeID == "" {
		out.ForgeID = fallback.ForgeID
	}
	if out.Author == "" {
		out.Author = fallback.Author
	}
	if out.AlbumArtist == "" {
		out.AlbumArtist = fallback.AlbumArtist
	}
	if out.Title == "" {
		out.Title = fallback.Title
	}
	if out.Album == "" {
		out.Album = fallback.Album
	}
	if out.Subtitle == "" {
		out.Subtitle = fallback.Subtitle
	}
	if out.Series == "" {
		out.Series = fallback.Series
	}
	if out.SeriesIndex == "" {
		out.SeriesIndex = fallback.SeriesIndex
	}
	if out.Narrator == "" {
		out.Narrator = fallback.Narrator
	}
	if out.Year == nil && fallback.Year != nil {
		y := *fallback.Year
		out.Year = &y
	}
	if out.Genre == "" {
		out.Genre = fallback.Genre
	}
	if out.Publisher == "" {
		out.Publisher = fallback.Publisher
	}
	if out.Language == "" {
		out.Language = fallback.Language
	}
	if out.AudibleASIN == "" {
		out.AudibleASIN = fallback.AudibleASIN
	}
	if out.AudibleLocale == "" {
		out.AudibleLocale = fallback.AudibleLocale
	}
	if out.Comment == "" {
		out.Comment = fallback.Comment
	}
	return out
}

func readMP4TagsNative(path string) (Metadata, error) {
	f, err := mp4tag.Open(path)
	if err != nil {
		return Metadata{}, fmt.Errorf("opening MP4 %q: %w", path, err)
	}
	defer f.Close()
	f.UpperCustom(true)

	t, err := f.Read()
	if err != nil {
		return Metadata{}, fmt.Errorf("reading MP4 tags %q: %w", path, err)
	}
	if t == nil {
		return Metadata{}, nil
	}

	m := Metadata{
		ForgeID:       lookupCI(t.Custom, identity.ForgeIDTagName),
		Author:        strings.TrimSpace(t.Artist),
		AlbumArtist:   strings.TrimSpace(t.AlbumArtist),
		Title:         strings.TrimSpace(t.Title),
		Album:         strings.TrimSpace(t.Album),
		Subtitle:      lookupCI(t.Custom, tagSubtitle),
		Series:        lookupCI(t.Custom, tagSeries),
		SeriesIndex:   firstNonEmpty(lookupCI(t.Custom, tagSeriesPart), lookupCI(t.Custom, "PART"), lookupCI(t.Custom, "SERIES_PART")),
		Narrator:      firstNonEmpty(t.Narrator, t.Composer, lookupCI(t.Custom, tagNarrator)),
		Year:          parseYearPtr(t.Year, t.Date),
		Genre:         strings.TrimSpace(t.CustomGenre),
		Publisher:     strings.TrimSpace(t.Publisher),
		Language:      lookupCI(t.Custom, tagLanguage),
		AudibleASIN:   firstNonEmpty(lookupCI(t.Custom, tagAudibleASIN), lookupCI(t.Custom, "ASIN")),
		AudibleLocale: lookupCI(t.Custom, tagAudibleLocale),
		Comment:       strings.TrimSpace(t.Comment),
	}
	return m, nil
}

func writeMP4TagsFFmpeg(ctx context.Context, path string, target Metadata) error {
	bin, err := RequireBinary("ffmpeg")
	if err != nil {
		return err
	}
	origInfo, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat MP4 %q: %w", path, err)
	}

	dir := filepath.Dir(path)
	ext := filepath.Ext(path)
	tmpFile, err := os.CreateTemp(dir, "."+filepath.Base(path)+".forge-tmp-*"+ext)
	if err != nil {
		return fmt.Errorf("creating temp MP4 for %q: %w", path, err)
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	cleanup := func() { _ = os.Remove(tmpPath) }

	yearStr := ""
	if target.Year != nil && *target.Year > 0 {
		yearStr = strconv.Itoa(*target.Year)
	}
	tagPairs := map[string]string{
		identity.ForgeIDTagName: target.ForgeID,
		"artist":                target.Author,
		"album_artist":          target.AlbumArtist,
		"title":                 target.Title,
		"album":                 target.Album,
		tagSubtitle:             target.Subtitle,
		tagSeries:               target.Series,
		tagSeriesPart:           target.SeriesIndex,
		"composer":              target.Narrator,
		tagNarrator:             target.Narrator,
		"date":                  yearStr,
		"genre":                 target.Genre,
		"publisher":             target.Publisher,
		tagLanguage:             target.Language,
		tagAudibleASIN:          target.AudibleASIN,
		"ASIN":                  "", // clear legacy alias so AUDIBLE_ASIN is authoritative
		"comment":               target.Comment,
		"description":           target.Comment,
	}

	args := []string{
		"-y", "-v", "error",
		"-i", path,
		"-map", "0:a",
		"-map", "0:v?",
		"-map_chapters", "0",
		"-c", "copy",
		"-movflags", "+faststart+use_metadata_tags",
	}
	for k, v := range tagPairs {
		args = append(args, "-metadata", k+"="+v)
	}
	args = append(args, "-f", "ipod", tmpPath)

	cmd := exec.CommandContext(ctx, bin, args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		cleanup()
		return fmt.Errorf("ffmpeg writing MP4 tags to %q: %w (%s)", path, err, strings.TrimSpace(string(out)))
	}
	if _, err := readOGGTags(ctx, tmpPath); err != nil {
		cleanup()
		return fmt.Errorf("verifying MP4 tags on %q: %w", path, err)
	}
	if err := os.Chmod(tmpPath, origInfo.Mode().Perm()); err != nil {
		cleanup()
		return fmt.Errorf("preserving permissions on %q: %w", path, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		cleanup()
		return fmt.Errorf("replacing MP4 %q atomically: %w", path, err)
	}
	return nil
}

func writeMP4Tags(path string, target Metadata) error {
	f, err := mp4tag.Open(path)
	if err != nil {
		return fmt.Errorf("opening MP4 %q: %w", path, err)
	}
	defer f.Close()
	f.UpperCustom(true)

	existing, err := f.Read()
	if err != nil {
		return fmt.Errorf("reading existing MP4 tags %q: %w", path, err)
	}

	custom := make(map[string]string)
	if existing != nil {
		for k, v := range existing.Custom {
			custom[strings.ToUpper(k)] = v
		}
	}

	setOrDelete := func(key, val string) {
		key = strings.ToUpper(key)
		if strings.TrimSpace(val) == "" {
			delete(custom, key)
		} else {
			custom[key] = strings.TrimSpace(val)
		}
	}

	setOrDelete(identity.ForgeIDTagName, target.ForgeID)
	setOrDelete(tagSubtitle, target.Subtitle)
	setOrDelete(tagSeries, target.Series)
	setOrDelete(tagSeriesPart, target.SeriesIndex)
	setOrDelete(tagLanguage, target.Language)
	setOrDelete(tagAudibleASIN, target.AudibleASIN)
	delete(custom, "ASIN")

	var delStrings []string
	// Rebuild custom map cleanly so cleared freeform atoms are removed.
	delStrings = append(delStrings, "allcustom")

	out := &mp4tag.MP4Tags{
		Artist:      target.Author,
		AlbumArtist: target.AlbumArtist,
		Title:       target.Title,
		Album:       target.Album,
		Narrator:    target.Narrator,
		Composer:    target.Narrator,
		CustomGenre: target.Genre,
		Publisher:   target.Publisher,
		Comment:     target.Comment,
		Custom:      custom,
	}

	if target.Author == "" {
		delStrings = append(delStrings, "artist")
	}
	if target.AlbumArtist == "" {
		delStrings = append(delStrings, "albumartist")
	}
	if target.Title == "" {
		delStrings = append(delStrings, "title")
	}
	if target.Album == "" {
		delStrings = append(delStrings, "album")
	}
	if target.Narrator == "" {
		delStrings = append(delStrings, "narrator", "composer")
	}
	if target.Genre == "" {
		delStrings = append(delStrings, "customgenre", "genre")
	}
	if target.Publisher == "" {
		delStrings = append(delStrings, "publisher")
	}
	if target.Comment == "" {
		delStrings = append(delStrings, "comment")
	}
	if target.Year != nil && *target.Year > 0 {
		out.Year = int32(*target.Year)
		out.Date = strconv.Itoa(*target.Year)
	} else {
		delStrings = append(delStrings, "year", "date")
	}

	if err := f.Write(out, delStrings); err != nil {
		return fmt.Errorf("writing MP4 tags to %q: %w", path, err)
	}
	return nil
}

// --- MP3 / ID3v2 ---

func readMP3Tags(path string) (Metadata, error) {
	tag, err := id3v2.Open(path, id3v2.Options{Parse: true})
	if err != nil {
		return Metadata{}, fmt.Errorf("opening MP3 %q: %w", path, err)
	}
	defer tag.Close()

	txxx := make(map[string]string)
	for _, frame := range tag.GetFrames(tag.CommonID("User defined text information frame")) {
		if u, ok := frame.(id3v2.UserDefinedTextFrame); ok {
			txxx[strings.ToUpper(strings.TrimSpace(u.Description))] = strings.TrimSpace(u.Value)
		}
	}

	var comment string
	for _, frame := range tag.GetFrames(tag.CommonID("Comments")) {
		if c, ok := frame.(id3v2.CommentFrame); ok && strings.TrimSpace(c.Text) != "" {
			comment = strings.TrimSpace(c.Text)
			break
		}
	}

	m := Metadata{
		ForgeID:       txxx[identity.ForgeIDTagName],
		Author:        strings.TrimSpace(tag.Artist()),
		AlbumArtist:   strings.TrimSpace(tag.GetTextFrame("TPE2").Text),
		Title:         strings.TrimSpace(tag.Title()),
		Album:         strings.TrimSpace(tag.Album()),
		Subtitle:      firstNonEmpty(tag.GetTextFrame("TIT3").Text, txxx[tagSubtitle]),
		Series:        txxx[tagSeries],
		SeriesIndex:   firstNonEmpty(txxx[tagSeriesPart], txxx["PART"], txxx["SERIES_PART"]),
		Narrator:      firstNonEmpty(tag.GetTextFrame("TCOM").Text, txxx[tagNarrator]),
		Year:          parseYearPtr(0, tag.Year()),
		Genre:         strings.TrimSpace(tag.Genre()),
		Publisher:     strings.TrimSpace(tag.GetTextFrame("TPUB").Text),
		Language:      firstNonEmpty(tag.GetTextFrame("TLAN").Text, txxx[tagLanguage]),
		AudibleASIN:   firstNonEmpty(txxx[tagAudibleASIN], txxx["ASIN"]),
		AudibleLocale: txxx[tagAudibleLocale],
		Comment:       comment,
	}
	return m, nil
}

func writeMP3Tags(path string, target Metadata) error {
	tag, err := id3v2.Open(path, id3v2.Options{Parse: true})
	if err != nil {
		return fmt.Errorf("opening MP3 %q: %w", path, err)
	}
	defer tag.Close()
	tag.SetDefaultEncoding(id3v2.EncodingUTF8)

	setText := func(id, val string) {
		tag.DeleteFrames(id)
		if strings.TrimSpace(val) != "" {
			tag.AddTextFrame(id, id3v2.EncodingUTF8, strings.TrimSpace(val))
		}
	}

	setText("TPE1", target.Author)
	setText("TPE2", target.AlbumArtist)
	setText("TIT2", target.Title)
	setText("TALB", target.Album)
	setText("TIT3", target.Subtitle)
	setText("TCOM", target.Narrator)
	setText("TCON", target.Genre)
	setText("TPUB", target.Publisher)
	setText("TLAN", target.Language)
	if target.Year != nil && *target.Year > 0 {
		setText("TDRC", strconv.Itoa(*target.Year))
		tag.DeleteFrames("TYER")
	} else {
		tag.DeleteFrames("TDRC")
		tag.DeleteFrames("TYER")
	}

	tag.DeleteFrames("COMM")
	if target.Comment != "" {
		tag.AddCommentFrame(id3v2.CommentFrame{
			Encoding: id3v2.EncodingUTF8,
			Language: "eng",
			Text:     target.Comment,
		})
	}

	// Preserve unrelated TXXX frames while updating managed keys.
	managed := map[string]string{
		identity.ForgeIDTagName: target.ForgeID,
		tagSeries:               target.Series,
		tagSeriesPart:           target.SeriesIndex,
		tagAudibleASIN:          target.AudibleASIN,
	}
	txxxID := tag.CommonID("User defined text information frame")
	existing := tag.GetFrames(txxxID)
	tag.DeleteFrames(txxxID)
	for _, frame := range existing {
		u, ok := frame.(id3v2.UserDefinedTextFrame)
		if !ok {
			continue
		}
		upper := strings.ToUpper(strings.TrimSpace(u.Description))
		if _, isManaged := managed[upper]; isManaged || upper == "ASIN" {
			continue
		}
		tag.AddUserDefinedTextFrame(u)
	}
	for k, v := range managed {
		if strings.TrimSpace(v) == "" {
			continue
		}
		tag.AddUserDefinedTextFrame(id3v2.UserDefinedTextFrame{
			Encoding:    id3v2.EncodingUTF8,
			Description: k,
			Value:       strings.TrimSpace(v),
		})
	}

	if err := tag.Save(); err != nil {
		return fmt.Errorf("saving MP3 tags to %q: %w", path, err)
	}
	return nil
}

// --- FLAC Vorbis Comments ---

func readFLACTags(path string) (Metadata, error) {
	f, err := flac.ParseFile(path)
	if err != nil {
		return Metadata{}, fmt.Errorf("parsing FLAC %q: %w", path, err)
	}

	vals := make(map[string]string)
	for _, meta := range f.Meta {
		if meta.Type != flac.VorbisComment {
			continue
		}
		cmt, err := flacvorbis.ParseFromMetaDataBlock(*meta)
		if err != nil {
			return Metadata{}, fmt.Errorf("parsing FLAC vorbis comments %q: %w", path, err)
		}
		for _, entry := range cmt.Comments {
			k, v, ok := strings.Cut(entry, "=")
			if !ok {
				continue
			}
			upper := strings.ToUpper(strings.TrimSpace(k))
			if vals[upper] == "" && strings.TrimSpace(v) != "" {
				vals[upper] = strings.TrimSpace(v)
			}
		}
	}

	return metadataFromFlatMap(vals), nil
}

func writeFLACTags(path string, target Metadata) error {
	f, err := flac.ParseFile(path)
	if err != nil {
		return fmt.Errorf("parsing FLAC %q: %w", path, err)
	}

	var (
		cmt *flacvorbis.MetaDataBlockVorbisComment
		idx = -1
	)
	for i, meta := range f.Meta {
		if meta.Type == flac.VorbisComment {
			parsed, err := flacvorbis.ParseFromMetaDataBlock(*meta)
			if err != nil {
				return fmt.Errorf("parsing FLAC vorbis comments %q: %w", path, err)
			}
			cmt = parsed
			idx = i
			break
		}
	}
	if cmt == nil {
		cmt = flacvorbis.New()
	}

	managed := flatMapFromMetadata(target)
	filtered := make([]string, 0, len(cmt.Comments)+len(managed))
	for _, entry := range cmt.Comments {
		k, _, ok := strings.Cut(entry, "=")
		if ok {
			upper := strings.ToUpper(strings.TrimSpace(k))
			if _, isManaged := managed[upper]; isManaged || upper == "ASIN" {
				continue
			}
		}
		filtered = append(filtered, entry)
	}
	cmt.Comments = filtered

	for k, v := range managed {
		if strings.TrimSpace(v) == "" {
			continue
		}
		if err := cmt.Add(k, strings.TrimSpace(v)); err != nil {
			return fmt.Errorf("adding FLAC comment %s: %w", k, err)
		}
	}

	block := cmt.Marshal()
	if idx >= 0 {
		f.Meta[idx] = &block
	} else {
		f.Meta = append(f.Meta, &block)
	}

	if err := f.Save(path); err != nil {
		return fmt.Errorf("saving FLAC %q: %w", path, err)
	}
	return nil
}

// --- OGG Vorbis / Opus ---

func readOGGTags(ctx context.Context, path string) (Metadata, error) {
	bin, err := RequireBinary("ffprobe")
	if err != nil {
		return Metadata{}, err
	}
	cmd := exec.CommandContext(ctx, bin, "-v", "error", "-print_format", "json", "-show_format", "-show_streams", path)
	out, err := cmd.Output()
	if err != nil {
		return Metadata{}, fmt.Errorf("ffprobe reading OGG tags %q: %w", path, err)
	}

	var parsed ffprobeResponse
	if err := json.Unmarshal(out, &parsed); err != nil {
		return Metadata{}, fmt.Errorf("parsing OGG tags JSON %q: %w", path, err)
	}

	vals := make(map[string]string)
	for _, st := range parsed.Streams {
		for k, v := range st.Tags {
			if strings.TrimSpace(v) != "" {
				vals[strings.ToUpper(strings.TrimSpace(k))] = strings.TrimSpace(v)
			}
		}
	}
	for k, v := range parsed.Format.Tags {
		if strings.TrimSpace(v) != "" {
			vals[strings.ToUpper(strings.TrimSpace(k))] = strings.TrimSpace(v)
		}
	}
	return metadataFromFlatMap(vals), nil
}

func writeOGGTags(ctx context.Context, path string, target Metadata) error {
	bin, err := RequireBinary("ffmpeg")
	if err != nil {
		return err
	}
	origInfo, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat OGG %q: %w", path, err)
	}

	dir := filepath.Dir(path)
	ext := filepath.Ext(path)
	tmpFile, err := os.CreateTemp(dir, "."+filepath.Base(path)+".forge-tmp-*"+ext)
	if err != nil {
		return fmt.Errorf("creating temp OGG for %q: %w", path, err)
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	cleanup := func() { _ = os.Remove(tmpPath) }

	args := []string{"-y", "-v", "error", "-i", path, "-map", "0", "-c", "copy"}
	for k, v := range flatMapFromMetadata(target) {
		args = append(args, "-metadata:s:a:0", k+"="+v, "-metadata", k+"="+v)
	}
	args = append(args, tmpPath)

	cmd := exec.CommandContext(ctx, bin, args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		cleanup()
		return fmt.Errorf("ffmpeg writing OGG tags to %q: %w (%s)", path, err, strings.TrimSpace(string(out)))
	}

	if _, err := readOGGTags(ctx, tmpPath); err != nil {
		cleanup()
		return fmt.Errorf("verifying OGG tags on %q: %w", path, err)
	}
	if err := os.Chmod(tmpPath, origInfo.Mode().Perm()); err != nil {
		cleanup()
		return fmt.Errorf("preserving permissions on %q: %w", path, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		cleanup()
		return fmt.Errorf("replacing OGG %q atomically: %w", path, err)
	}
	return nil
}

func metadataFromFlatMap(vals map[string]string) Metadata {
	return Metadata{
		ForgeID:       vals[identity.ForgeIDTagName],
		Author:        firstNonEmpty(vals["ARTIST"], vals["AUTHOR"], vals["ALBUM_ARTIST"], vals["ALBUMARTIST"]),
		AlbumArtist:   firstNonEmpty(vals["ALBUM_ARTIST"], vals["ALBUMARTIST"]),
		Title:         firstNonEmpty(vals["TITLE"], vals["ALBUM"]),
		Album:         firstNonEmpty(vals["ALBUM"], vals["TITLE"]),
		Subtitle:      vals[tagSubtitle],
		Series:        vals[tagSeries],
		SeriesIndex:   firstNonEmpty(vals[tagSeriesPart], vals["PART"], vals["SERIES_PART"]),
		Narrator:      firstNonEmpty(vals[tagNarrator], vals["COMPOSER"]),
		Year:          parseYearPtr(0, firstNonEmpty(vals["DATE"], vals["YEAR"], vals["RELEASETIME"])),
		Genre:         vals["GENRE"],
		Publisher:     vals["PUBLISHER"],
		Language:      vals[tagLanguage],
		AudibleASIN:   firstNonEmpty(vals[tagAudibleASIN], vals["ASIN"]),
		AudibleLocale: vals[tagAudibleLocale],
		Comment:       firstNonEmpty(vals["COMMENT"], vals["DESCRIPTION"], vals["SYNOPSIS"]),
	}
}

func flatMapFromMetadata(m Metadata) map[string]string {
	yearStr := ""
	if m.Year != nil && *m.Year > 0 {
		yearStr = strconv.Itoa(*m.Year)
	}
	return map[string]string{
		identity.ForgeIDTagName: m.ForgeID,
		"ARTIST":                m.Author,
		"ALBUMARTIST":           m.AlbumArtist,
		"TITLE":                 m.Title,
		"ALBUM":                 m.Album,
		tagSubtitle:             m.Subtitle,
		tagSeries:               m.Series,
		tagSeriesPart:           m.SeriesIndex,
		tagNarrator:             m.Narrator,
		"DATE":                  yearStr,
		"GENRE":                 m.Genre,
		"PUBLISHER":             m.Publisher,
		tagLanguage:             m.Language,
		tagAudibleASIN:          m.AudibleASIN,
		"COMMENT":               m.Comment,
	}
}

func lookupCI(m map[string]string, key string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[key]; ok {
		return strings.TrimSpace(v)
	}
	for k, v := range m {
		if strings.EqualFold(k, key) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func parseYearPtr(intYear int32, dateStr string) *int {
	if intYear > 0 {
		y := int(intYear)
		return &y
	}
	trimmed := strings.TrimSpace(dateStr)
	if len(trimmed) >= 4 {
		if y, err := strconv.Atoi(trimmed[:4]); err == nil && y > 0 {
			return &y
		}
	}
	return nil
}
