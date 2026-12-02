package phone

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func TestQualityRecordingSeparatesDirectionsWithoutChangingTheMix(t *testing.T) {
	path := filepath.Join(t.TempDir(), "call_quality_mixed.wav")
	recorder, err := newDirectionalRecorder(path, true, true, true)
	if err != nil {
		t.Fatal(err)
	}
	local := pcmToMuLaw(1200)
	remote := pcmToMuLaw(-700)
	recorder.Add(mixToIMS, repeatByte(local, browserSamplesPerFrame))
	recorder.Add(mixFromIMS, repeatByte(remote, browserSamplesPerFrame))
	if err := recorder.Close(); err != nil {
		t.Fatal(err)
	}
	stereo, err := os.ReadFile(qualityWAVPath(path))
	if err != nil {
		t.Fatal(err)
	}
	if binary.LittleEndian.Uint16(stereo[22:]) != 2 || binary.LittleEndian.Uint32(stereo[40:]) != browserSamplesPerFrame*4 ||
		int16(binary.LittleEndian.Uint16(stereo[44:])) != muLawToPCM(local) ||
		int16(binary.LittleEndian.Uint16(stereo[46:])) != muLawToPCM(remote) {
		t.Fatal("stereo recording has incorrect sample layout")
	}
	mono, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if binary.LittleEndian.Uint16(mono[22:]) != 1 || len(stereo)-44 != 2*(len(mono)-44) {
		t.Fatal("mono and stereo recordings do not share the same timeline")
	}
}
