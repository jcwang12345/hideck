package callquality

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode"
)

const maxSeconds = 30 * 60

type Whisper struct {
	Executable  string
	Model       string
	TempDir     string
	LowPriority bool
}

func LocalWhisper() Whisper {
	binary := strings.TrimSpace(os.Getenv("SKY_CARD_QUALITY_WHISPER"))
	model := strings.TrimSpace(os.Getenv("SKY_CARD_QUALITY_MODEL"))
	if binary == "" {
		binary = "data/call-quality/whisper-cli"
	}
	if model == "" {
		model = "data/call-quality/ggml-tiny.bin"
	}
	return Whisper{Executable: binary, Model: model}
}

func (w Whisper) Available() bool {
	executable, e1 := os.Stat(w.Executable)
	model, e2 := os.Stat(w.Model)
	return e1 == nil && executable.Mode().IsRegular() && executable.Mode()&0o111 != 0 &&
		e2 == nil && model.Mode().IsRegular() && model.Size() > 0
}

func Sidecar(recording string) string { return strings.TrimSuffix(recording, ".mp3") + "_quality.wav" }

func openRecordingForTranscription(root *os.Root, recording, audioMode string) (*os.File, string, error) {
	if audioMode == "both" || audioMode == "remote" {
		file, err := root.Open(Sidecar(recording))
		if !errors.Is(err, os.ErrNotExist) {
			return file, "sidecar", err
		}
	}
	file, err := root.Open(strings.TrimSuffix(recording, ".mp3") + ".wav")
	if !errors.Is(err, os.ErrNotExist) {
		return file, "wav", err
	}
	file, err = root.Open(recording)
	return file, "mp3", err
}

func (w Whisper) Transcribe(ctx context.Context, dir, recording, audioMode string, callDuration int64) ([]Segment, string, int64, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, "", 0, err
	}
	defer root.Close()
	temp, err := os.MkdirTemp(w.TempDir, "sky-card-quality-")
	if err != nil {
		return nil, "", 0, err
	}
	defer os.RemoveAll(temp)
	file, kind, err := openRecordingForTranscription(root, recording, audioMode)
	if err != nil {
		return nil, "", 0, err
	}
	defer file.Close()
	if kind == "mp3" {
		rows, err := w.transcribeMP3(ctx, file, temp, callDuration)
		return rows, "mixed", callDuration * 1000, err
	}
	if kind == "wav" {
		audioMode = "mixed"
	}
	wav, channels, rate, err := readPCM(file)
	if err != nil {
		return nil, "", 0, err
	}
	if channels == 1 {
		audioMode = "mixed"
	}
	if audioMode == "mixed" && channels != 1 {
		return nil, "", 0, errors.New("mixed recording has unexpected channels")
	}
	segments := make([]Segment, 0)
	frames := len(wav) / (2 * channels)
	duration := int64(frames) * 1000 / int64(rate)
	roles := []string{"unknown"}
	if channels == 2 {
		roles = []string{"agent", "remote"}
	}
	for channel, role := range roles {
		if audioMode == "remote" && role == "agent" {
			continue
		}
		base := filepath.Join(temp, role)
		offset, windows, err := writeChannel(base+".wav", wav, frames, rate, channels, channel)
		if err != nil {
			return nil, "", 0, err
		}
		if len(windows) == 0 {
			continue
		}
		rows, err := w.run(ctx, base, base+".wav", role, offset, duration)
		if err != nil {
			return nil, "", 0, err
		}
		alignSpeechWindows(rows, windows, duration)
		segments = append(segments, rows...)
	}
	sort.SliceStable(segments, func(i, j int) bool { return segments[i].StartMS < segments[j].StartMS })
	for i := range segments {
		segments[i].ID = i + 1
	}
	return segments, audioMode, duration, nil
}

func (w Whisper) transcribeMP3(ctx context.Context, source io.Reader, dir string, duration int64) ([]Segment, error) {
	if duration > maxSeconds {
		return nil, ErrAudioLong
	}
	base := filepath.Join(dir, "mixed")
	destination, err := os.OpenFile(base+".mp3", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	const maxMP3Bytes = 32 << 20
	size, copyErr := io.Copy(destination, io.LimitReader(source, maxMP3Bytes+1))
	if err := errors.Join(copyErr, destination.Close()); err != nil {
		return nil, err
	}
	if size > maxMP3Bytes {
		return nil, ErrAudioLong
	}
	rows, err := w.run(ctx, base, base+".mp3", "unknown", 0, int64(maxSeconds)*1000)
	for i := range rows {
		rows[i].ID = i + 1
	}
	return rows, err
}

func (w Whisper) run(ctx context.Context, base, input, role string, offset, duration int64) ([]Segment, error) {
	args := []string{"-m", w.Model, "-f", input, "-l", "auto", "-t", "1", "-p", "1",
		"-oj", "-of", base, "-np", "-ng", "-sow", "-ml", "90"}
	executable := w.Executable
	if w.LowPriority {
		args = append([]string{"-n", "10", executable}, args...)
		executable = "nice"
	}
	cmd := exec.CommandContext(ctx, executable, args...)
	if w.LowPriority {
		cmd.Env = append(os.Environ(), "OPENBLAS_NUM_THREADS=1", "OPENBLAS_DEFAULT_NUM_THREADS=1", "OMP_NUM_THREADS=1")
	}
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(base + ".json")
	if err != nil {
		return nil, err
	}
	var output struct {
		Transcription []struct {
			Offsets struct {
				From int64
				To   int64
			}
			Text string
		}
	}
	if err := json.Unmarshal(data, &output); err != nil {
		return nil, err
	}
	segments := make([]Segment, 0, len(output.Transcription))
	for _, row := range output.Transcription {
		start, end := max(0, row.Offsets.From+offset), min(duration, row.Offsets.To+offset)
		content := strings.TrimSpace(row.Text)
		if end <= start || !strings.ContainsFunc(content, unicode.IsLetter) ||
			strings.HasPrefix(content, "[") && strings.HasSuffix(content, "]") ||
			strings.HasPrefix(content, "(") && strings.HasSuffix(content, ")") {
			continue
		}
		segments = append(segments, Segment{StartMS: start, EndMS: end, Role: role, Text: content})
	}
	return segments, nil
}

func readPCM(file *os.File, sampleRates ...int) ([]byte, int, int, error) {
	if len(sampleRates) == 0 {
		sampleRates = []int{8000, 16000}
	}
	invalid := errors.New("invalid PCM WAV")
	var riff [12]byte
	if _, err := io.ReadFull(file, riff[:]); err != nil || string(riff[:4]) != "RIFF" || string(riff[8:]) != "WAVE" {
		return nil, 0, 0, invalid
	}
	var channels, rate int
	for {
		var chunk [8]byte
		if _, err := io.ReadFull(file, chunk[:]); err != nil {
			return nil, 0, 0, invalid
		}
		size := int(binary.LittleEndian.Uint32(chunk[4:]))
		switch string(chunk[:4]) {
		case "fmt ":
			var format [16]byte
			if size < len(format) {
				return nil, 0, 0, invalid
			}
			if _, err := io.ReadFull(file, format[:]); err != nil || binary.LittleEndian.Uint16(format[:]) != 1 ||
				binary.LittleEndian.Uint16(format[14:]) != 16 {
				return nil, 0, 0, invalid
			}
			channels, rate = int(binary.LittleEndian.Uint16(format[2:])), int(binary.LittleEndian.Uint32(format[4:]))
			size -= len(format)
		case "data":
			if (channels != 1 && channels != 2) || !slices.Contains(sampleRates, rate) || size == 0 || size%(channels*2) != 0 {
				return nil, 0, 0, invalid
			}
			if size > maxSeconds*rate*channels*2 {
				return nil, 0, 0, ErrAudioLong
			}
			pcm := make([]byte, size)
			_, err := io.ReadFull(file, pcm)
			return pcm, channels, rate, err
		}
		if _, err := file.Seek(int64(size+size%2), io.SeekCurrent); err != nil {
			return nil, 0, 0, invalid
		}
	}
}

var ErrAudioLong = errors.New("录音超过当前本地转写上限（30 分钟）")

type speechWindow struct {
	start, end int64
}

// Use unambiguous pauses to tighten model timestamps on telephone audio.
// If utterances and detected islands disagree, retain the transcription timings.
func alignSpeechWindows(segments []Segment, windows []speechWindow, duration int64) {
	if len(segments) != len(windows) {
		return
	}
	for i, window := range windows {
		if segments[i].StartMS >= window.end || segments[i].EndMS <= window.start {
			return
		}
	}
	for i, window := range windows {
		segments[i].StartMS = max(0, window.start-140)
		segments[i].EndMS = min(duration, window.end+180)
	}
}

func findSpeechWindows(sample func(int) int16, frames, rate int) []speechWindow {
	interval := rate / 50
	windows := make([]speechWindow, 0, 4)
	var current speechWindow
	for i := 0; i < frames; i += interval {
		var sum int64
		for j := i; j < min(i+interval, frames); j++ {
			value := int64(sample(j))
			sum += value * value
		}
		if sum < int64(interval)*250*250 {
			continue
		}
		start := int64(i) * 1000 / int64(rate)
		end := min(start+20, int64(frames)*1000/int64(rate))
		if current.end == 0 || start-current.end > 850 {
			if current.end-current.start >= 120 {
				windows = append(windows, current)
			}
			current.start = start
		}
		current.end = end
	}
	if current.end-current.start >= 120 {
		windows = append(windows, current)
	}
	return windows
}

func writeChannel(path string, wav []byte, frames, rate, channels, channel int) (int64, []speechWindow, error) {
	sample := func(i int) int16 { return int16(binary.LittleEndian.Uint16(wav[(i*channels+channel)*2:])) }
	windows := findSpeechWindows(sample, frames, rate)
	if len(windows) == 0 {
		return 0, nil, nil
	}
	first := max(0, int(windows[0].start)*rate/1000-rate/4)
	end := min(frames, int(windows[len(windows)-1].end)*rate/1000+rate/2)
	factor := 16000 / rate
	pcm := make([]byte, (end-first)*factor*2+44)
	copy(pcm, "RIFF")
	binary.LittleEndian.PutUint32(pcm[4:], uint32(len(pcm)-8))
	copy(pcm[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(pcm[16:], 16)
	binary.LittleEndian.PutUint16(pcm[20:], 1)
	binary.LittleEndian.PutUint16(pcm[22:], 1)
	binary.LittleEndian.PutUint32(pcm[24:], 16000)
	binary.LittleEndian.PutUint32(pcm[28:], 32000)
	binary.LittleEndian.PutUint16(pcm[32:], 2)
	binary.LittleEndian.PutUint16(pcm[34:], 16)
	copy(pcm[36:], "data")
	binary.LittleEndian.PutUint32(pcm[40:], uint32(len(pcm)-44))
	for i := first; i < end; i++ {
		pos, value := 44+(i-first)*factor*2, sample(i)
		binary.LittleEndian.PutUint16(pcm[pos:], uint16(value))
		if factor == 2 {
			next := sample(min(i+1, frames-1))
			binary.LittleEndian.PutUint16(pcm[pos+2:], uint16((int(value)+int(next))/2))
		}
	}
	return int64(first) * 1000 / int64(rate), windows, os.WriteFile(path, pcm, 0o600)
}
