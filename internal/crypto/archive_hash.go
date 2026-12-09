package crypto

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
)

const maxArchiveSize = 1024 * 1024

func ArchiveHash(uncompressedJSON []byte) string {
	hash := sha256.Sum256(uncompressedJSON)
	return hex.EncodeToString(hash[:])
}

// ValidArchiveID checks the content-address format, also safe as a filename.
func ValidArchiveID(id string) bool {
	if len(id) != 64 {
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func VerifyArchiveGzip(gzipBytes []byte, expectedID string, expectedRawSize int) ([]byte, error) {
	if !ValidArchiveID(expectedID) || expectedRawSize < 1 || expectedRawSize > maxArchiveSize {
		return nil, errors.New("invalid archive manifest")
	}
	r, err := gzip.NewReader(bytes.NewReader(gzipBytes))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	raw, err := io.ReadAll(io.LimitReader(r, int64(expectedRawSize)+1))
	if err != nil {
		return nil, err
	}
	if len(raw) != expectedRawSize || ArchiveHash(raw) != expectedID {
		return nil, errors.New("archive size or hash mismatch")
	}
	return raw, nil
}
