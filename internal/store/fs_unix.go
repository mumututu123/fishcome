//go:build !windows

package store

import "os"

func replaceFile(src, dst string) error {
	return os.Rename(src, dst)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if closeErr := d.Close(); err == nil {
		err = closeErr
	}
	return err
}
