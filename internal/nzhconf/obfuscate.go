package nzhconf

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

// NZBHydra2 hides some settings with a key that is in its own source, the same on every
// install, so this is no secret:
// https://github.com/theotherp/nzbhydra2/blob/v9.6.0/core/src/main/java/org/nzbhydra/config/sensitive/SensitiveDataObfuscator.java
const (
	obfuscated    = "{OBF}"
	obfuscatedKey = "NZBHydra2-Obfuscation-Key-2024!"
	obfuscatedIV  = "NZBHydra2IV12345"
)

func obfuscator() (cipher.Block, error) {
	key := sha256.Sum256([]byte(obfuscatedKey))
	return aes.NewCipher(key[:aes.BlockSize])
}

func Reveal(stored string) (value string, hidden bool, err error) {
	encoded, hidden := strings.CutPrefix(stored, obfuscated)
	if !hidden {
		return stored, false, nil
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", true, fmt.Errorf("read a hidden setting: %w", err)
	}
	if len(data) == 0 || len(data)%aes.BlockSize != 0 {
		return "", true, errors.New("read a hidden setting: it is cut short")
	}
	block, err := obfuscator()
	if err != nil {
		return "", true, err
	}
	cipher.NewCBCDecrypter(block, []byte(obfuscatedIV)).CryptBlocks(data, data)
	pad := int(data[len(data)-1])
	if pad == 0 || pad > aes.BlockSize || !bytes.HasSuffix(data, bytes.Repeat([]byte{byte(pad)}, pad)) {
		return "", true, errors.New("read a hidden setting: it was hidden with another key")
	}
	return string(data[:len(data)-pad]), true, nil
}

func Hide(value string) (string, error) {
	block, err := obfuscator()
	if err != nil {
		return "", err
	}
	pad := aes.BlockSize - len(value)%aes.BlockSize
	data := append([]byte(value), bytes.Repeat([]byte{byte(pad)}, pad)...)
	cipher.NewCBCEncrypter(block, []byte(obfuscatedIV)).CryptBlocks(data, data)
	return obfuscated + base64.StdEncoding.EncodeToString(data), nil
}
