package media

import (
	"bytes"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// buildSyntheticM4B constructs a minimal structurally valid ISO-BMFF M4B byte buffer.
func buildSyntheticM4B(handlerType string, chunkOffset uint32) []byte {
	// ftyp: major_brand="M4B ", minor_version=0, compat="isom"
	ftypPayload := []byte("M4B \x00\x00\x00\x00isom")
	ftyp := makeBox("ftyp", ftypPayload)

	// mdat: 16 bytes of dummy AAC frames
	mdatPayload := bytes.Repeat([]byte{0xAA}, 16)
	mdat := makeBox("mdat", mdatPayload)

	// If caller didn't specify a custom chunk offset, point right at mdat payload.
	if chunkOffset == 0 {
		chunkOffset = uint32(len(ftyp) + 8)
	}

	// mvhd v0: 20 bytes minimum (version=0, timescale=1000, duration=5000 => 5.0s)
	mvhdPayload := make([]byte, 100)
	binary.BigEndian.PutUint32(mvhdPayload[12:16], 1000)
	binary.BigEndian.PutUint32(mvhdPayload[16:20], 5000)
	mvhd := makeBox("mvhd", mvhdPayload)

	// hdlr: version+flags(4), pre_defined(4), handler_type(4), reserved(12)
	hdlrPayload := make([]byte, 24)
	copy(hdlrPayload[8:12], handlerType)
	hdlr := makeBox("hdlr", hdlrPayload)

	// stsd: version+flags(4), entry_count(4), entry(size=16, codec="mp4a", ...)
	stsdPayload := make([]byte, 24)
	binary.BigEndian.PutUint32(stsdPayload[4:8], 1)
	binary.BigEndian.PutUint32(stsdPayload[8:12], 16)
	copy(stsdPayload[12:16], "mp4a")
	stsd := makeBox("stsd", stsdPayload)

	// stco: version+flags(4), entry_count=1(4), offset(4)
	stcoPayload := make([]byte, 12)
	binary.BigEndian.PutUint32(stcoPayload[4:8], 1)
	binary.BigEndian.PutUint32(stcoPayload[8:12], chunkOffset)
	stco := makeBox("stco", stcoPayload)

	stbl := makeBox("stbl", append(stsd, stco...))
	minf := makeBox("minf", stbl)
	mdia := makeBox("mdia", append(hdlr, minf...))
	trak := makeBox("trak", mdia)
	moov := makeBox("moov", append(mvhd, trak...))

	var out bytes.Buffer
	out.Write(ftyp)
	out.Write(mdat)
	out.Write(moov)
	return out.Bytes()
}

func TestValidateM4B_SyntheticCases(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	// 1. Valid synthetic M4B
	validPath := filepath.Join(dir, "valid.m4b")
	validBytes := buildSyntheticM4B("soun", 0)
	if err := os.WriteFile(validPath, validBytes, 0o644); err != nil {
		t.Fatalf("write valid: %v", err)
	}
	res := ValidateM4B(validPath)
	if !res.Valid {
		t.Fatalf("expected valid M4B, got %+v", res)
	}
	if res.Codec != "mp4a" || res.AudioTracks != 1 || res.DurationSec != 5.0 {
		t.Errorf("unexpected M4BValidation details: %+v", res)
	}

	// 2. Non-.m4b extension rejected
	mp3Path := filepath.Join(dir, "audio.mp3")
	if err := os.WriteFile(mp3Path, validBytes, 0o644); err != nil {
		t.Fatalf("write mp3: %v", err)
	}
	if r := ValidateM4B(mp3Path); r.Valid || !strings.Contains(r.Reason, ".m4b") {
		t.Errorf("expected extension rejection, got %+v", r)
	}

	// 3. Truncated M4B rejected
	truncPath := filepath.Join(dir, "truncated.m4b")
	if err := os.WriteFile(truncPath, validBytes[:len(validBytes)-10], 0o644); err != nil {
		t.Fatalf("write truncated: %v", err)
	}
	if r := ValidateM4B(truncPath); r.Valid {
		t.Errorf("expected truncated M4B to fail, got %+v", r)
	}

	// 4. Corrupt stco offset pointing past EOF rejected
	badOffPath := filepath.Join(dir, "badoff.m4b")
	if err := os.WriteFile(badOffPath, buildSyntheticM4B("soun", 999999), 0o644); err != nil {
		t.Fatalf("write badoff: %v", err)
	}
	if r := ValidateM4B(badOffPath); r.Valid || !strings.Contains(r.Reason, "out of file bounds") {
		t.Errorf("expected out-of-bounds stco failure, got %+v", r)
	}

	// 5. Video-only MP4 with no audio ("soun") track rejected
	noAudioPath := filepath.Join(dir, "video_only.m4b")
	if err := os.WriteFile(noAudioPath, buildSyntheticM4B("vide", 0), 0o644); err != nil {
		t.Fatalf("write video_only: %v", err)
	}
	if r := ValidateM4B(noAudioPath); r.Valid || !strings.Contains(r.Reason, "no valid audio track") {
		t.Errorf("expected no audio track failure, got %+v", r)
	}

	// 6. Plain text renamed to .m4b rejected
	txtPath := filepath.Join(dir, "fake.m4b")
	if err := os.WriteFile(txtPath, []byte("not really an audiobook container at all!!"), 0o644); err != nil {
		t.Fatalf("write fake: %v", err)
	}
	if r := ValidateM4B(txtPath); r.Valid {
		t.Errorf("expected fake text .m4b to fail, got %+v", r)
	}
}

func TestValidateM4B_RealFFmpegFile(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}

	path := filepath.Join(t.TempDir(), "real.m4b")
	args := []string{
		"-y", "-v", "error",
		"-f", "lavfi", "-i", "anullsrc=r=44100:cl=mono",
		"-t", "2",
		"-c:a", "aac",
		"-b:a", "64k",
		"-f", "ipod",
		path,
	}
	if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v (%s)", err, string(out))
	}

	res := ValidateM4B(path)
	if !res.Valid {
		t.Fatalf("real ffmpeg M4B failed ValidateM4B: %+v", res)
	}
	if res.Codec != "mp4a" || res.AudioTracks != 1 || res.DurationSec < 1.5 {
		t.Errorf("unexpected real M4B validation metadata: %+v", res)
	}
}
