package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"path"
	"regexp"
)

// A dish photo is named by its content: the first 8 bytes of its SHA-256 in
// hex, and an extension for its type, e.g. "3f2a9c01d4e5b6a7.jpg". A name
// therefore never changes meaning, and the relay can check that a photo is
// the one the menu names.

var imageName = regexp.MustCompile(`^[0-9a-f]{16}\.(jpg|png|webp)$`)

var imageTypes = map[string]string{"image/jpeg": ".jpg", "image/png": ".png", "image/webp": ".webp"}

// ImageName returns the name for a photo, or false if data is not a JPEG,
// PNG or WebP image.
func ImageName(data []byte) (string, bool) {
	ext, ok := imageTypes[http.DetectContentType(data)]
	if !ok {
		return "", false
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8]) + ext, true
}

// ValidImageName reports whether name is shaped like ImageName's names, so
// it is safe to use as a file name.
func ValidImageName(name string) bool { return imageName.MatchString(name) }

// CheckImage reports whether data is the photo name names.
func CheckImage(name string, data []byte) error {
	if len(data) > MaxImageBytes {
		return errors.New("image is too big")
	}
	got, ok := ImageName(data)
	if !ok {
		return errors.New("not a JPEG, PNG or WebP image")
	}
	if got != name {
		return errors.New("image does not match its name")
	}
	return nil
}

// ImageType is the Content-Type to serve a photo with.
func ImageType(name string) string {
	switch path.Ext(name) {
	case ".png":
		return "image/png"
	case ".webp":
		return "image/webp"
	}
	return "image/jpeg"
}
