package aivoice

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

func LocalEncryption(directory string) (cipher.AEAD, error) {
	if err := os.MkdirAll(directory, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(directory, "private.key")
	key, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		key = make([]byte, 32)
		rand.Read(key)
		file, createErr := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if createErr != nil {
			return nil, createErr
		}
		_, writeErr := file.Write(key)
		writeErr = errors.Join(writeErr, file.Sync(), file.Close())
		if writeErr != nil {
			_ = os.Remove(path)
			return nil, writeErr
		}
	} else if err != nil {
		return nil, err
	}
	if len(key) != 32 {
		return nil, errors.New("invalid AI voice local encryption key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

type privateCustomer struct {
	Name, Condition string
	HealthCondition string `json:",omitempty"`
}

func SealPrivate(key cipher.AEAD, item Customer, recipientID string) ([]byte, error) {
	if item.Name == "" && item.Condition == "" && item.HealthCondition == "" {
		return nil, nil
	}
	private, err := json.Marshal(privateCustomer{item.Name, item.Condition, item.HealthCondition})
	if err != nil {
		return nil, err
	}
	return key.Seal(nil, nil, private, []byte(recipientID)), nil
}

func OpenHealthCondition(key cipher.AEAD, item Recipient) (string, error) {
	if len(item.Private) == 0 {
		return "", nil
	}
	data, err := key.Open(nil, nil, item.Private, []byte(item.ID))
	if err != nil {
		return "", err
	}
	var private privateCustomer
	if err := json.Unmarshal(data, &private); err != nil {
		return "", err
	}
	return private.HealthCondition, nil
}

func WriteAudio(directory, id string, pcm []byte) error {
	file, err := os.CreateTemp(directory, ".outreach-audio-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(pcm)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), AudioPath(directory, id))
}

func AudioPath(directory, id string) string { return filepath.Join(directory, id+".pcm") }

func WAV(pcm []byte, sampleRate int) []byte {
	var out bytes.Buffer
	out.Grow(len(pcm) + 44)
	out.WriteString("RIFF")
	binary.Write(&out, binary.LittleEndian, uint32(len(pcm)+36))
	out.WriteString("WAVEfmt ")
	binary.Write(&out, binary.LittleEndian, uint32(16))
	binary.Write(&out, binary.LittleEndian, uint16(1))
	binary.Write(&out, binary.LittleEndian, uint16(1))
	binary.Write(&out, binary.LittleEndian, uint32(sampleRate))
	binary.Write(&out, binary.LittleEndian, uint32(sampleRate*2))
	binary.Write(&out, binary.LittleEndian, uint16(2))
	binary.Write(&out, binary.LittleEndian, uint16(16))
	out.WriteString("data")
	binary.Write(&out, binary.LittleEndian, uint32(len(pcm)))
	out.Write(pcm)
	return out.Bytes()
}
