package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
)

// Cipher шифрує файли алгоритмом AES-256-GCM.
// Формат збережених даних: nonce (12 байт) || шифротекст з тегом автентичності.
type Cipher struct {
	aead cipher.AEAD
}

func NewCipher(keyBase64 string) (*Cipher, error) {
	key, err := base64.StdEncoding.DecodeString(keyBase64)
	if err != nil || len(key) != 32 {
		return nil, errors.New("ENCRYPTION_KEY must be a base64-encoded 32-byte key (generate with: storage genkey)")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Cipher{aead: aead}, nil
}

// Seal шифрує дані. aad (ключ об'єкта) прив'язує шифротекст до місця зберігання:
// підміна файлу іншим ключем призведе до помилки розшифрування.
func (c *Cipher) Seal(plain []byte, aad string) ([]byte, error) {
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return c.aead.Seal(nonce, nonce, plain, []byte(aad)), nil
}

func (c *Cipher) Open(data []byte, aad string) ([]byte, error) {
	n := c.aead.NonceSize()
	if len(data) < n {
		return nil, errors.New("ciphertext too short")
	}
	return c.aead.Open(nil, data[:n], data[n:], []byte(aad))
}
