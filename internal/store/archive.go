package store

import (
	"errors"
	"os"
	"path/filepath"

	fishcrypto "fishcome/internal/crypto"
)

func (s *Store) PutArchiveRaw(id string, rawGzip []byte, expectedRawSize int) error {
	if _, err := fishcrypto.VerifyArchiveGzip(rawGzip, id, expectedRawSize); err != nil {
		return err
	}
	dir := filepath.Join(s.dir, "archives")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, id+"-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := writeSynced(f, rawGzip); err != nil {
		return err
	}
	if err := replaceFile(f.Name(), filepath.Join(dir, id+".gz")); err != nil {
		return err
	}
	return syncDir(dir)
}

func (s *Store) GetArchiveRaw(id string) ([]byte, error) {
	if !fishcrypto.ValidArchiveID(id) {
		return nil, errors.New("invalid archive ID")
	}
	return os.ReadFile(filepath.Join(s.dir, "archives", id+".gz"))
}
