package main

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"net/http"
)

var errUnsupported = errors.New("unsupported file type")

// Дозволені типи (визначаються за вмістом файлу, а не за розширенням чи заголовком клієнта).
// SVG навмисно виключено: він може містити скрипти.
var allowedTypes = map[string]string{
	"image/jpeg": ".jpg",
	"image/png":  ".png",
	"image/gif":  ".gif",
	"image/webp": ".webp",
}

const maxPixels = 100_000_000 // захист від «бомб розпакування» (наприклад, 20000x20000)

// validateImage перевіряє, що дані справді є зображенням дозволеного формату, і повертає MIME-тип.
func validateImage(data []byte) (string, error) {
	if len(data) == 0 {
		return "", errors.New("file is empty")
	}
	contentType := http.DetectContentType(data)
	if _, ok := allowedTypes[contentType]; !ok {
		return "", fmt.Errorf("%w: %s", errUnsupported, contentType)
	}
	switch contentType {
	case "image/jpeg", "image/png", "image/gif":
		cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			return "", errors.New("file is not a valid image")
		}
		if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > maxPixels {
			return "", errors.New("image dimensions are not allowed")
		}
	}
	return contentType, nil
}
