package media

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const maxValidMoovBytes int64 = 256 << 20

// M4BValidation describes the result of structural ISO-BMFF M4B container validation.
type M4BValidation struct {
	Valid       bool    `json:"valid"`
	Reason      string  `json:"reason,omitempty"`
	Codec       string  `json:"codec,omitempty"`
	DurationSec float64 `json:"duration_sec,omitempty"`
	AudioTracks int     `json:"audio_tracks,omitempty"`
}

// ValidateM4B performs fast, pure-Go structural validation of an M4B audiobook file
// without reading multi-hundred-MB mdat audio payloads. It verifies:
//   - .m4b extension and non-empty regular file
//   - complete, non-truncated top-level ISO-BMFF box chain matching exact file size
//   - valid ftyp header, non-empty mdat payload, and readable moov box
//   - positive mvhd movie duration
//   - at least one "soun" audio track with sample entry (stsd) and valid stco/co64
//     chunk offsets strictly within [8, fileSize) across all tracks.
func ValidateM4B(path string) M4BValidation {
	ext := filepath.Ext(path)
	if !strings.EqualFold(ext, ".m4b") {
		return M4BValidation{Valid: false, Reason: fmt.Sprintf("expected .m4b extension, got %q", ext)}
	}

	info, err := os.Stat(path)
	if err != nil {
		return M4BValidation{Valid: false, Reason: fmt.Sprintf("cannot access file: %v", err)}
	}
	if info.IsDir() {
		return M4BValidation{Valid: false, Reason: "path is a directory, not an M4B file"}
	}
	fileSize := info.Size()
	if fileSize < 32 {
		return M4BValidation{Valid: false, Reason: fmt.Sprintf("file too small (%d bytes)", fileSize)}
	}

	f, err := os.Open(path)
	if err != nil {
		return M4BValidation{Valid: false, Reason: fmt.Sprintf("cannot open file: %v", err)}
	}
	defer f.Close()

	topBoxes, err := scanTopLevelBoxes(f, fileSize)
	if err != nil {
		return M4BValidation{Valid: false, Reason: fmt.Sprintf("corrupt/truncated container: %v", err)}
	}

	var (
		ftypBox *mp4Box
		moovBox *mp4Box
		mdatSum int64
	)
	for i := range topBoxes {
		b := &topBoxes[i]
		switch b.Type {
		case "ftyp":
			if ftypBox == nil {
				ftypBox = b
			}
		case "moov":
			if moovBox == nil {
				moovBox = b
			}
		case "mdat":
			if b.Size > b.HeaderSize {
				mdatSum += b.Size - b.HeaderSize
			}
		}
	}

	if ftypBox == nil {
		return M4BValidation{Valid: false, Reason: "missing ftyp header box"}
	}
	if ftypBox.Size-ftypBox.HeaderSize < 8 {
		return M4BValidation{Valid: false, Reason: "truncated ftyp box"}
	}
	var brand [4]byte
	if _, err := f.ReadAt(brand[:], ftypBox.Offset+ftypBox.HeaderSize); err != nil {
		return M4BValidation{Valid: false, Reason: fmt.Sprintf("reading ftyp brand: %v", err)}
	}
	if !isPrintable4CC(brand[:]) {
		return M4BValidation{Valid: false, Reason: "invalid ftyp major brand"}
	}

	if mdatSum <= 0 {
		return M4BValidation{Valid: false, Reason: "missing or empty mdat media data box"}
	}
	if moovBox == nil {
		return M4BValidation{Valid: false, Reason: "missing moov metadata box"}
	}
	if moovBox.Size > maxValidMoovBytes {
		return M4BValidation{Valid: false, Reason: fmt.Sprintf("moov box abnormally large (%d bytes)", moovBox.Size)}
	}

	moovBuf := make([]byte, moovBox.Size)
	if _, err := f.ReadAt(moovBuf, moovBox.Offset); err != nil {
		return M4BValidation{Valid: false, Reason: fmt.Sprintf("reading moov box: %v", err)}
	}
	moovChildren, err := parseChildBoxes(moovBuf[moovBox.HeaderSize:])
	if err != nil {
		return M4BValidation{Valid: false, Reason: fmt.Sprintf("invalid moov structure: %v", err)}
	}
	moovPayload := moovBuf[moovBox.HeaderSize:]

	var (
		hasMvhd     bool
		durationSec float64
		audioTracks int
		primaryCode string
	)
	for _, ch := range moovChildren {
		body := moovPayload[ch.Offset+ch.HeaderSize : ch.Offset+ch.Size]
		switch ch.Type {
		case "mvhd":
			dur, mErr := parseMVHDDuration(body)
			if mErr != nil {
				return M4BValidation{Valid: false, Reason: mErr.Error()}
			}
			hasMvhd = true
			durationSec = dur
		case "trak":
			isAudio, codec, tErr := validateMP4Track(body, fileSize)
			if tErr != nil {
				return M4BValidation{Valid: false, Reason: tErr.Error()}
			}
			if isAudio {
				audioTracks++
				if primaryCode == "" {
					primaryCode = codec
				}
			}
		}
	}

	if !hasMvhd {
		return M4BValidation{Valid: false, Reason: "missing mvhd movie header in moov"}
	}
	if durationSec <= 0 {
		return M4BValidation{Valid: false, Reason: "movie header reports zero duration"}
	}
	if audioTracks == 0 {
		return M4BValidation{Valid: false, Reason: "no valid audio track found in moov"}
	}

	return M4BValidation{
		Valid:       true,
		Codec:       primaryCode,
		DurationSec: durationSec,
		AudioTracks: audioTracks,
	}
}

func isPrintable4CC(b []byte) bool {
	if len(b) != 4 {
		return false
	}
	for _, c := range b {
		if c < 0x20 || c > 0x7e {
			return false
		}
	}
	return true
}

func parseMVHDDuration(body []byte) (float64, error) {
	if len(body) < 20 {
		return 0, fmt.Errorf("truncated mvhd box")
	}
	version := body[0]
	switch version {
	case 0:
		timescale := binary.BigEndian.Uint32(body[12:16])
		duration := binary.BigEndian.Uint32(body[16:20])
		if timescale == 0 {
			return 0, fmt.Errorf("mvhd has zero timescale")
		}
		return float64(duration) / float64(timescale), nil
	case 1:
		if len(body) < 32 {
			return 0, fmt.Errorf("truncated v1 mvhd box")
		}
		timescale := binary.BigEndian.Uint32(body[20:24])
		duration := binary.BigEndian.Uint64(body[24:32])
		if timescale == 0 {
			return 0, fmt.Errorf("mvhd has zero timescale")
		}
		return float64(duration) / float64(timescale), nil
	default:
		return 0, fmt.Errorf("unsupported mvhd version %d", version)
	}
}

func validateMP4Track(trakBody []byte, fileSize int64) (isAudio bool, codec string, err error) {
	trakChildren, err := parseChildBoxes(trakBody)
	if err != nil {
		return false, "", fmt.Errorf("invalid trak box: %w", err)
	}
	for _, tc := range trakChildren {
		if tc.Type != "mdia" {
			continue
		}
		mdiaBody := trakBody[tc.Offset+tc.HeaderSize : tc.Offset+tc.Size]
		mdiaChildren, err := parseChildBoxes(mdiaBody)
		if err != nil {
			return false, "", fmt.Errorf("invalid mdia box: %w", err)
		}

		var handlerType string
		var minfBody []byte
		for _, mc := range mdiaChildren {
			mBody := mdiaBody[mc.Offset+mc.HeaderSize : mc.Offset+mc.Size]
			switch mc.Type {
			case "hdlr":
				if len(mBody) >= 12 {
					handlerType = string(mBody[8:12])
				}
			case "minf":
				minfBody = mBody
			}
		}

		if len(minfBody) == 0 {
			continue
		}
		minfChildren, err := parseChildBoxes(minfBody)
		if err != nil {
			return false, "", fmt.Errorf("invalid minf box: %w", err)
		}
		for _, mfc := range minfChildren {
			if mfc.Type != "stbl" {
				continue
			}
			stblBody := minfBody[mfc.Offset+mfc.HeaderSize : mfc.Offset+mfc.Size]
			stblChildren, err := parseChildBoxes(stblBody)
			if err != nil {
				return false, "", fmt.Errorf("invalid stbl box: %w", err)
			}

			var (
				trackCodec string
				chunkCount int64
			)
			for _, sc := range stblChildren {
				sBody := stblBody[sc.Offset+sc.HeaderSize : sc.Offset+sc.Size]
				switch sc.Type {
				case "stsd":
					if len(sBody) >= 16 {
						entryCount := binary.BigEndian.Uint32(sBody[4:8])
						if entryCount > 0 && isPrintable4CC(sBody[12:16]) {
							trackCodec = strings.TrimSpace(string(sBody[12:16]))
						}
					}
				case "stco":
					if len(sBody) < 8 {
						return false, "", fmt.Errorf("truncated stco box")
					}
					count := int64(binary.BigEndian.Uint32(sBody[4:8]))
					if 8+count*4 > int64(len(sBody)) {
						return false, "", fmt.Errorf("stco entry count %d exceeds box bounds", count)
					}
					for i := int64(0); i < count; i++ {
						off := int64(binary.BigEndian.Uint32(sBody[8+i*4 : 12+i*4]))
						if off < 8 || off >= fileSize {
							return false, "", fmt.Errorf("stco chunk offset %d out of file bounds (%d)", off, fileSize)
						}
					}
					chunkCount += count
				case "co64":
					if len(sBody) < 8 {
						return false, "", fmt.Errorf("truncated co64 box")
					}
					count := int64(binary.BigEndian.Uint32(sBody[4:8]))
					if 8+count*8 > int64(len(sBody)) {
						return false, "", fmt.Errorf("co64 entry count %d exceeds box bounds", count)
					}
					for i := int64(0); i < count; i++ {
						off := int64(binary.BigEndian.Uint64(sBody[8+i*8 : 16+i*8]))
						if off < 8 || off >= fileSize {
							return false, "", fmt.Errorf("co64 chunk offset %d out of file bounds (%d)", off, fileSize)
						}
					}
					chunkCount += count
				}
			}

			if handlerType == "soun" {
				if trackCodec == "" {
					return false, "", fmt.Errorf("audio track missing sample description (stsd)")
				}
				if chunkCount == 0 {
					return false, "", fmt.Errorf("audio track has no media chunks")
				}
				return true, trackCodec, nil
			}
		}
	}
	return false, "", nil
}

// InspectMP4ContainerHealth performs fast, pure-Go inspection of an MP4/M4B/M4A
// file's moov box (without reading mdat payloads or spawning ffprobe) to detect
// whether cover artwork is present (embedded covr / vide track / folder cover)
// and how many chapters are defined (QuickTime text track or Nero chpl atom).
func InspectMP4ContainerHealth(path string) (hasCover bool, chapterCount int, ok bool) {
	ext := strings.ToLower(filepath.Ext(path))
	if ext != ".m4b" && ext != ".m4a" && ext != ".mp4" {
		return false, 0, false
	}

	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() < 32 {
		return false, 0, false
	}

	f, err := os.Open(path)
	if err != nil {
		return false, 0, false
	}
	defer f.Close()

	topBoxes, err := scanTopLevelBoxes(f, info.Size())
	if err != nil {
		return false, 0, false
	}

	var moovBox *mp4Box
	for i := range topBoxes {
		if topBoxes[i].Type == "moov" {
			moovBox = &topBoxes[i]
			break
		}
	}
	if moovBox == nil || moovBox.Size > maxValidMoovBytes {
		return false, 0, false
	}

	moovBuf := make([]byte, moovBox.Size)
	if _, err := f.ReadAt(moovBuf, moovBox.Offset); err != nil {
		return false, 0, false
	}
	moovPayload := moovBuf[moovBox.HeaderSize:]
	moovChildren, err := parseChildBoxes(moovPayload)
	if err != nil {
		return false, 0, false
	}

	var (
		qtChapters   int
		neroChapters int
	)

	for _, ch := range moovChildren {
		body := moovPayload[ch.Offset+ch.HeaderSize : ch.Offset+ch.Size]
		switch ch.Type {
		case "udta":
			cov, chpl := inspectUDTAHealth(body)
			if cov {
				hasCover = true
			}
			if chpl > neroChapters {
				neroChapters = chpl
			}
		case "trak":
			isVid, textSamples := inspectTrakHealth(body)
			if isVid {
				hasCover = true
			}
			if textSamples > qtChapters {
				qtChapters = textSamples
			}
		}
	}

	if !hasCover && HasFolderCover(filepath.Dir(path)) {
		hasCover = true
	}
	chapterCount = max(qtChapters, neroChapters)
	return hasCover, chapterCount, true
}

func inspectUDTAHealth(udtaBody []byte) (hasCover bool, neroChapters int) {
	children, err := parseChildBoxes(udtaBody)
	if err != nil {
		return false, 0
	}
	for _, ch := range children {
		body := udtaBody[ch.Offset+ch.HeaderSize : ch.Offset+ch.Size]
		switch ch.Type {
		case "meta":
			if len(body) < 4 {
				continue
			}
			metaChildren, err := parseChildBoxes(body[4:])
			if err != nil {
				continue
			}
			for _, mc := range metaChildren {
				if mc.Type != "ilst" {
					continue
				}
				ilstBody := body[4+mc.Offset+mc.HeaderSize : 4+mc.Offset+mc.Size]
				ilstItems, err := parseChildBoxes(ilstBody)
				if err != nil {
					continue
				}
				for _, item := range ilstItems {
					if item.Type != "covr" {
						continue
					}
					covrBody := ilstBody[item.Offset+item.HeaderSize : item.Offset+item.Size]
					dataBoxes, err := parseChildBoxes(covrBody)
					if err != nil {
						continue
					}
					for _, db := range dataBoxes {
						if db.Type == "data" && db.Size-db.HeaderSize > 8 {
							hasCover = true
							break
						}
					}
				}
			}
		case "chpl":
			// Nero chpl FullBox:
			// version 1 (FFmpeg standard): [0..3] ver/flags, [4..7] reserved, [8] uint8 count
			// version 0: [0..3] ver/flags, [4] uint8 count (or [5] if [4]==0 and len>5)
			if len(body) >= 9 && body[0] == 1 {
				neroChapters = max(neroChapters, int(body[8]))
			} else if len(body) >= 5 && body[0] == 0 {
				cnt := int(body[4])
				if cnt == 0 && len(body) >= 6 {
					cnt = int(body[5])
				}
				neroChapters = max(neroChapters, cnt)
			}
		}
	}
	return hasCover, neroChapters
}

func inspectTrakHealth(trakBody []byte) (isVideoCover bool, chapterSamples int) {
	trakChildren, err := parseChildBoxes(trakBody)
	if err != nil {
		return false, 0
	}
	for _, tc := range trakChildren {
		if tc.Type != "mdia" {
			continue
		}
		mdiaBody := trakBody[tc.Offset+tc.HeaderSize : tc.Offset+tc.Size]
		mdiaChildren, err := parseChildBoxes(mdiaBody)
		if err != nil {
			continue
		}
		var (
			handler  string
			minfBody []byte
		)
		for _, mc := range mdiaChildren {
			mBody := mdiaBody[mc.Offset+mc.HeaderSize : mc.Offset+mc.Size]
			switch mc.Type {
			case "hdlr":
				if len(mBody) >= 12 {
					handler = string(mBody[8:12])
				}
			case "minf":
				minfBody = mBody
			}
		}
		if handler == "vide" {
			isVideoCover = true
			continue
		}
		if handler != "text" && handler != "sbtl" {
			continue
		}
		if len(minfBody) == 0 {
			continue
		}
		minfChildren, err := parseChildBoxes(minfBody)
		if err != nil {
			continue
		}
		for _, mfc := range minfChildren {
			if mfc.Type != "stbl" {
				continue
			}
			stblBody := minfBody[mfc.Offset+mfc.HeaderSize : mfc.Offset+mfc.Size]
			stblChildren, err := parseChildBoxes(stblBody)
			if err != nil {
				continue
			}
			for _, sc := range stblChildren {
				if sc.Type != "stsz" {
					continue
				}
				sBody := stblBody[sc.Offset+sc.HeaderSize : sc.Offset+sc.Size]
				if len(sBody) >= 12 {
					count := int(binary.BigEndian.Uint32(sBody[8:12]))
					if count > chapterSamples {
						chapterSamples = count
					}
				}
			}
		}
	}
	return isVideoCover, chapterSamples
}
