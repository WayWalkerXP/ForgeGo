package media

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/waywalkerxp/forgego/internal/identity"
)

// mp4Box describes a single ISO-BMFF box header and byte range in a file or buffer.
type mp4Box struct {
	Type       string
	Offset     int64 // byte offset of box header
	Size       int64 // total box size including header
	HeaderSize int64 // 8 for normal size, 16 for 64-bit largesize
}

// writeMP4Atoms safely updates iTunes metadata atoms (moov.udta.meta.ilst) and/or
// cover artwork (covr) in an MP4/M4B container without re-encoding or dropping streams.
//
// Unlike go-mp4tag, this shifts chunk offsets in BOTH 32-bit stco AND 64-bit co64
// boxes across EVERY trak (audio + QuickTime text chapter tracks + others), preserving
// all chapter titles, embedded cover art, and Nero chpl atoms intact.
func writeMP4Atoms(path string, target *Metadata, newCover []byte, coverType uint32) error {
	origInfo, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat MP4 %q: %w", path, err)
	}

	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("opening MP4 %q: %w", path, err)
	}
	defer f.Close()

	topBoxes, err := scanTopLevelBoxes(f, origInfo.Size())
	if err != nil {
		return fmt.Errorf("scanning MP4 boxes in %q: %w", path, err)
	}

	moovIdx := -1
	for i, b := range topBoxes {
		if b.Type == "moov" {
			moovIdx = i
			break
		}
	}
	if moovIdx < 0 {
		return fmt.Errorf("MP4 %q has no moov box", path)
	}
	moovBox := topBoxes[moovIdx]

	moovBuf := make([]byte, moovBox.Size)
	if _, err := f.ReadAt(moovBuf, moovBox.Offset); err != nil {
		return fmt.Errorf("reading moov box from %q: %w", path, err)
	}

	newMoov, err := rebuildMoovWithTags(moovBuf, moovBox.HeaderSize, target, newCover, coverType)
	if err != nil {
		return fmt.Errorf("rebuilding moov for %q: %w", path, err)
	}

	delta := int64(len(newMoov)) - moovBox.Size
	oldMoovEnd := moovBox.Offset + moovBox.Size

	// Shift stco/co64 offsets pointing after oldMoovEnd across EVERY trak (including
	// QuickTime chapter text tracks). If upgrading any stco -> co64 grows moov further,
	// iterate until moov size stabilizes.
	if delta != 0 {
		newMoov, err = shiftAllTrackOffsets(newMoov, oldMoovEnd, delta)
		if err != nil {
			return fmt.Errorf("updating MP4 chunk offsets for %q: %w", path, err)
		}
	}

	dir := filepath.Dir(path)
	ext := filepath.Ext(path)
	tmpFile, err := os.CreateTemp(dir, "."+filepath.Base(path)+".forge-tmp-*"+ext)
	if err != nil {
		return fmt.Errorf("creating temp MP4 for %q: %w", path, err)
	}
	tmpPath := tmpFile.Name()
	cleanup := func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}

	// 1. Stream-copy everything before moov verbatim.
	if moovBox.Offset > 0 {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			cleanup()
			return fmt.Errorf("seeking MP4 start: %w", err)
		}
		if _, err := io.CopyN(tmpFile, f, moovBox.Offset); err != nil {
			cleanup()
			return fmt.Errorf("copying prefix before moov: %w", err)
		}
	}

	// 2. Write rebuilt moov box.
	if _, err := tmpFile.Write(newMoov); err != nil {
		cleanup()
		return fmt.Errorf("writing rebuilt moov: %w", err)
	}

	// 3. Stream-copy everything after old moov verbatim.
	remaining := origInfo.Size() - oldMoovEnd
	if remaining > 0 {
		if _, err := f.Seek(oldMoovEnd, io.SeekStart); err != nil {
			cleanup()
			return fmt.Errorf("seeking past moov: %w", err)
		}
		if _, err := io.CopyN(tmpFile, f, remaining); err != nil {
			cleanup()
			return fmt.Errorf("copying payload after moov: %w", err)
		}
	}

	if err := tmpFile.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("syncing temp MP4: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("closing temp MP4: %w", err)
	}
	_ = f.Close()

	if err := os.Chmod(tmpPath, origInfo.Mode().Perm()); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("preserving permissions on %q: %w", path, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("replacing MP4 %q atomically: %w", path, err)
	}
	return nil
}

func scanTopLevelBoxes(f *os.File, fileSize int64) ([]mp4Box, error) {
	var boxes []mp4Box
	var off int64
	var hdr [16]byte

	for off < fileSize {
		if fileSize-off < 8 {
			return nil, fmt.Errorf("truncated box header at offset %d", off)
		}
		if _, err := f.ReadAt(hdr[:8], off); err != nil {
			return nil, err
		}
		size32 := binary.BigEndian.Uint32(hdr[0:4])
		boxType := string(hdr[4:8])
		var size int64
		var hdrSize int64 = 8

		switch size32 {
		case 0:
			size = fileSize - off
		case 1:
			if fileSize-off < 16 {
				return nil, fmt.Errorf("truncated extended box header at offset %d", off)
			}
			if _, err := f.ReadAt(hdr[8:16], off+8); err != nil {
				return nil, err
			}
			size = int64(binary.BigEndian.Uint64(hdr[8:16]))
			hdrSize = 16
		default:
			size = int64(size32)
		}
		if size < hdrSize || off+size > fileSize {
			return nil, fmt.Errorf("invalid box %q size=%d at offset %d (fileSize=%d)", boxType, size, off, fileSize)
		}
		boxes = append(boxes, mp4Box{
			Type:       boxType,
			Offset:     off,
			Size:       size,
			HeaderSize: hdrSize,
		})
		off += size
	}
	return boxes, nil
}

func parseChildBoxes(data []byte) ([]mp4Box, error) {
	var boxes []mp4Box
	off := int64(0)
	total := int64(len(data))

	for off < total {
		if total-off < 8 {
			break
		}
		size32 := binary.BigEndian.Uint32(data[off : off+4])
		boxType := string(data[off+4 : off+8])
		var size int64
		var hdrSize int64 = 8
		switch size32 {
		case 0:
			size = total - off
		case 1:
			if total-off < 16 {
				return nil, fmt.Errorf("truncated extended child box %q", boxType)
			}
			size = int64(binary.BigEndian.Uint64(data[off+8 : off+16]))
			hdrSize = 16
		default:
			size = int64(size32)
		}
		if size < hdrSize || off+size > total {
			return nil, fmt.Errorf("invalid child box %q size=%d at %d (parent=%d)", boxType, size, off, total)
		}
		boxes = append(boxes, mp4Box{
			Type:       boxType,
			Offset:     off,
			Size:       size,
			HeaderSize: hdrSize,
		})
		off += size
	}
	return boxes, nil
}

func makeBox(boxType string, payload []byte) []byte {
	total := 8 + len(payload)
	out := make([]byte, total)
	binary.BigEndian.PutUint32(out[0:4], uint32(total))
	copy(out[4:8], boxType[:4])
	copy(out[8:], payload)
	return out
}

func rebuildMoovWithTags(moovBuf []byte, moovHdrSize int64, target *Metadata, newCover []byte, coverType uint32) ([]byte, error) {
	children, err := parseChildBoxes(moovBuf[moovHdrSize:])
	if err != nil {
		return nil, err
	}

	var outPayload bytes.Buffer
	foundUDTA := false
	for _, ch := range children {
		raw := moovBuf[moovHdrSize+ch.Offset : moovHdrSize+ch.Offset+ch.Size]
		if ch.Type == "udta" && !foundUDTA {
			foundUDTA = true
			rebuiltUDTA, err := rebuildUDTA(raw[ch.HeaderSize:], target, newCover, coverType)
			if err != nil {
				return nil, err
			}
			outPayload.Write(rebuiltUDTA)
			continue
		}
		outPayload.Write(raw)
	}
	if !foundUDTA {
		rebuiltUDTA, err := rebuildUDTA(nil, target, newCover, coverType)
		if err != nil {
			return nil, err
		}
		outPayload.Write(rebuiltUDTA)
	}
	return makeBox("moov", outPayload.Bytes()), nil
}

func rebuildUDTA(udtaPayload []byte, target *Metadata, newCover []byte, coverType uint32) ([]byte, error) {
	children, err := parseChildBoxes(udtaPayload)
	if err != nil {
		return nil, err
	}

	var out bytes.Buffer
	foundMeta := false
	for _, ch := range children {
		raw := udtaPayload[ch.Offset : ch.Offset+ch.Size]
		if ch.Type == "meta" && !foundMeta {
			foundMeta = true
			rebuiltMeta, err := rebuildMeta(raw[ch.HeaderSize:], target, newCover, coverType)
			if err != nil {
				return nil, err
			}
			out.Write(rebuiltMeta)
			continue
		}
		// Preserve chpl (Nero chapters) and any other udta siblings intact!
		out.Write(raw)
	}
	if !foundMeta {
		rebuiltMeta, err := rebuildMeta(nil, target, newCover, coverType)
		if err != nil {
			return nil, err
		}
		out.Write(rebuiltMeta)
	}
	return makeBox("udta", out.Bytes()), nil
}

func rebuildMeta(metaPayload []byte, target *Metadata, newCover []byte, coverType uint32) ([]byte, error) {
	// ISO-BMFF 'meta' is a FullBox: 4 bytes version/flags followed by child boxes (hdlr, ilst, ...).
	var versionFlags [4]byte
	var childBytes []byte
	if len(metaPayload) >= 4 {
		copy(versionFlags[:], metaPayload[:4])
		childBytes = metaPayload[4:]
	}

	children, _ := parseChildBoxes(childBytes)

	var (
		existingIlst []byte
		otherBoxes   bytes.Buffer
		hasHdlr      bool
	)
	for _, ch := range children {
		raw := childBytes[ch.Offset : ch.Offset+ch.Size]
		switch ch.Type {
		case "ilst":
			existingIlst = raw[ch.HeaderSize:]
		case "hdlr":
			hasHdlr = true
			otherBoxes.Write(raw)
		case "free":
			// Drop stale padding inside meta; rebuilt compactly.
		default:
			otherBoxes.Write(raw)
		}
	}

	var metaOut bytes.Buffer
	metaOut.Write(versionFlags[:])
	if !hasHdlr {
		metaOut.Write(makeMdirHdlrBox())
	}
	metaOut.Write(otherBoxes.Bytes())

	newIlst, err := rebuildIlst(existingIlst, target, newCover, coverType)
	if err != nil {
		return nil, err
	}
	metaOut.Write(newIlst)

	return makeBox("meta", metaOut.Bytes()), nil
}

func makeMdirHdlrBox() []byte {
	// Standard iTunes metadata handler box: FullBox(4) + pre_defined(4) + "mdir" + "appl" + reserved(12) + NUL(1)
	p := make([]byte, 25)
	copy(p[8:12], "mdir")
	copy(p[12:16], "appl")
	return makeBox("hdlr", p)
}

var managedStdAtoms = map[string]struct{}{
	"\xa9ART": {}, // artist
	"aART":    {}, // album artist
	"\xa9nam": {}, // title
	"\xa9alb": {}, // album
	"\xa9wrt": {}, // composer / narrator
	"\xa9day": {}, // year / date
	"\xa9gen": {}, // custom genre
	"gnre":    {}, // standard numeric genre (clear when writing ©gen)
	"\xa9cmt": {}, // comment
	"desc":    {}, // short description
	"ldes":    {}, // long description
	"\xa9pub": {}, // publisher
}

var managedFreeformNames = map[string]struct{}{
	strings.ToUpper(identity.ForgeIDTagName): {},
	strings.ToUpper(tagSubtitle):             {},
	strings.ToUpper(tagSeries):               {},
	strings.ToUpper(tagSeriesPart):           {},
	"SERIES_PART":                            {},
	strings.ToUpper(tagNarrator):             {},
	strings.ToUpper(tagLanguage):             {},
	strings.ToUpper(tagAudibleASIN):          {},
	"ASIN":                                   {},
	"PUBLISHER":                              {},
}

func rebuildIlst(existingIlst []byte, target *Metadata, newCover []byte, coverType uint32) ([]byte, error) {
	children, _ := parseChildBoxes(existingIlst)

	var out bytes.Buffer
	for _, ch := range children {
		raw := existingIlst[ch.Offset : ch.Offset+ch.Size]
		if ch.Type == "covr" && len(newCover) > 0 {
			continue // replaced below
		}
		if target != nil {
			if _, managed := managedStdAtoms[ch.Type]; managed {
				continue
			}
			if ch.Type == "----" {
				mean, name := parseFreeformHeader(raw[ch.HeaderSize:])
				if strings.EqualFold(mean, "com.apple.iTunes") {
					if _, managed := managedFreeformNames[strings.ToUpper(name)]; managed {
						continue
					}
				}
			}
		}
		// Preserve all unmanaged atoms (including covr when not replacing cover, pgap, stik, ©too, etc.)!
		out.Write(raw)
	}

	if target != nil {
		writeUTF8Atom := func(atomType, val string) {
			if trimmed := strings.TrimSpace(val); trimmed != "" {
				out.Write(makeUTF8IlstAtom(atomType, trimmed))
			}
		}
		writeFreeform := func(name, val string) {
			if trimmed := strings.TrimSpace(val); trimmed != "" {
				out.Write(makeFreeformIlstAtom("com.apple.iTunes", name, trimmed))
			}
		}

		writeUTF8Atom("\xa9ART", target.Author)
		writeUTF8Atom("aART", firstNonEmpty(target.AlbumArtist, target.Author))
		writeUTF8Atom("\xa9nam", target.Title)
		writeUTF8Atom("\xa9alb", target.Album)
		writeUTF8Atom("\xa9wrt", target.Narrator)
		if target.Year != nil && *target.Year > 0 {
			writeUTF8Atom("\xa9day", strconv.Itoa(*target.Year))
		}
		writeUTF8Atom("\xa9gen", target.Genre)
		writeUTF8Atom("\xa9cmt", target.Comment)
		writeUTF8Atom("desc", target.Comment)
		writeUTF8Atom("\xa9pub", target.Publisher)

		writeFreeform(identity.ForgeIDTagName, target.ForgeID)
		writeFreeform(tagSubtitle, target.Subtitle)
		writeFreeform(tagSeries, target.Series)
		writeFreeform(tagSeriesPart, target.SeriesIndex)
		writeFreeform(tagNarrator, target.Narrator)
		writeFreeform(tagLanguage, target.Language)
		writeFreeform(tagAudibleASIN, target.AudibleASIN)
		writeFreeform("PUBLISHER", target.Publisher)
	}

	if len(newCover) > 0 {
		if coverType == 0 {
			coverType = 13 // JPEG default
		}
		out.Write(makeCovrIlstAtom(newCover, coverType))
	}

	return makeBox("ilst", out.Bytes()), nil
}

func makeDataBox(dataType uint32, val []byte) []byte {
	payload := make([]byte, 8+len(val))
	binary.BigEndian.PutUint32(payload[0:4], dataType)
	// bytes 4..8 are locale (0)
	copy(payload[8:], val)
	return makeBox("data", payload)
}

func makeUTF8IlstAtom(atomType, val string) []byte {
	return makeBox(atomType, makeDataBox(1, []byte(val)))
}

func makeCovrIlstAtom(imgData []byte, imgDataType uint32) []byte {
	return makeBox("covr", makeDataBox(imgDataType, imgData))
}

func makeFreeformIlstAtom(mean, name, val string) []byte {
	var p bytes.Buffer
	meanPayload := make([]byte, 4+len(mean))
	copy(meanPayload[4:], mean)
	p.Write(makeBox("mean", meanPayload))

	namePayload := make([]byte, 4+len(name))
	copy(namePayload[4:], name)
	p.Write(makeBox("name", namePayload))

	p.Write(makeDataBox(1, []byte(val)))
	return makeBox("----", p.Bytes())
}

func parseFreeformHeader(payload []byte) (mean, name string) {
	children, err := parseChildBoxes(payload)
	if err != nil {
		return "", ""
	}
	for _, ch := range children {
		body := payload[ch.Offset+ch.HeaderSize : ch.Offset+ch.Size]
		if len(body) <= 4 {
			continue
		}
		switch ch.Type {
		case "mean":
			mean = strings.TrimSpace(string(body[4:]))
		case "name":
			name = strings.TrimSpace(string(body[4:]))
		}
	}
	return mean, name
}

// shiftAllTrackOffsets walks every trak inside moov and shifts all stco (32-bit)
// and co64 (64-bit) chunk offsets >= minOffset by delta.
func shiftAllTrackOffsets(moovBuf []byte, minOffset int64, delta int64) ([]byte, error) {
	if delta == 0 || len(moovBuf) < 8 {
		return moovBuf, nil
	}
	out := append([]byte(nil), moovBuf...)
	if err := shiftOffsetsRecursive(out, 8, int64(len(out)), minOffset, delta); err != nil {
		return nil, err
	}
	return out, nil
}

func shiftOffsetsRecursive(buf []byte, start, end, minOffset, delta int64) error {
	off := start
	for off+8 <= end {
		size32 := binary.BigEndian.Uint32(buf[off : off+4])
		boxType := string(buf[off+4 : off+8])
		var size int64
		var hdrSize int64 = 8
		switch size32 {
		case 0:
			size = end - off
		case 1:
			if off+16 > end {
				return fmt.Errorf("truncated extended box %q inside moov", boxType)
			}
			size = int64(binary.BigEndian.Uint64(buf[off+8 : off+16]))
			hdrSize = 16
		default:
			size = int64(size32)
		}
		if size < hdrSize || off+size > end {
			return fmt.Errorf("invalid box %q inside moov (size=%d)", boxType, size)
		}

		bodyStart := off + hdrSize
		bodyEnd := off + size

		switch boxType {
		case "trak", "mdia", "minf", "stbl":
			if err := shiftOffsetsRecursive(buf, bodyStart, bodyEnd, minOffset, delta); err != nil {
				return err
			}
		case "stco":
			if bodyEnd-bodyStart < 8 {
				return fmt.Errorf("truncated stco box")
			}
			count := int64(binary.BigEndian.Uint32(buf[bodyStart+4 : bodyStart+8]))
			entriesStart := bodyStart + 8
			if entriesStart+count*4 > bodyEnd {
				return fmt.Errorf("stco entry count %d exceeds box bounds", count)
			}
			for i := int64(0); i < count; i++ {
				pos := entriesStart + i*4
				cur := int64(binary.BigEndian.Uint32(buf[pos : pos+4]))
				if cur >= minOffset {
					next := cur + delta
					if next < 0 || next > 0xffffffff {
						return fmt.Errorf("stco offset overflow (%d -> %d)", cur, next)
					}
					binary.BigEndian.PutUint32(buf[pos:pos+4], uint32(next))
				}
			}
		case "co64":
			if bodyEnd-bodyStart < 8 {
				return fmt.Errorf("truncated co64 box")
			}
			count := int64(binary.BigEndian.Uint32(buf[bodyStart+4 : bodyStart+8]))
			entriesStart := bodyStart + 8
			if entriesStart+count*8 > bodyEnd {
				return fmt.Errorf("co64 entry count %d exceeds box bounds", count)
			}
			for i := int64(0); i < count; i++ {
				pos := entriesStart + i*8
				cur := int64(binary.BigEndian.Uint64(buf[pos : pos+8]))
				if cur >= minOffset {
					next := cur + delta
					if next < 0 {
						return fmt.Errorf("co64 offset underflow (%d -> %d)", cur, next)
					}
					binary.BigEndian.PutUint64(buf[pos:pos+8], uint64(next))
				}
			}
		}

		off += size
	}
	return nil
}
