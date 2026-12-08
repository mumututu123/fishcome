package main

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/tc-hib/winres"
	"github.com/tc-hib/winres/version"
)

func main() {
	log.SetFlags(0)
	if len(os.Args) == 2 && os.Args[1] == "-check-signing" {
		if _, err := signingKey(); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 5 && os.Args[1] == "-verify-pub" {
		if err := verifyRelease(os.Args[3], os.Args[4], os.Args[2]); err != nil {
			log.Fatal(err)
		}
		return
	}
	if _, err := signingKey(); err != nil {
		log.Fatal(err)
	}
	if len(os.Args) != 5 && len(os.Args) != 6 {
		log.Fatal("用法：packaging <编译产物> <启动器路径> <www目录> <ZIP路径> [Windows版本]")
	}
	binary, launcher, webRoot, archive := os.Args[1], os.Args[2], os.Args[3], os.Args[4]
	if len(os.Args) == 6 {
		if err := writeWindowsVersion(binary, launcher, os.Args[5]); err != nil {
			log.Fatalf("写入 Windows 版本信息失败：%v", err)
		}
	} else if err := os.Rename(binary, launcher); err != nil {
		log.Fatal(err)
	}
	if err := writeArchive(archive, launcher, webRoot); err != nil {
		log.Fatalf("写入发行包失败：%v", err)
	}
}

func writeWindowsVersion(binary, launcher, release string) error {
	src, err := os.Open(binary)
	if err != nil {
		return err
	}
	defer src.Close()

	resources, err := winres.LoadFromEXE(src)
	if errors.Is(err, winres.ErrNoResources) {
		resources = &winres.ResourceSet{}
	} else if err != nil {
		return err
	}
	info := version.Info{}
	info.SetProductVersion(release)
	info.SetFileVersion(release)
	info.Set(version.LangDefault, version.ProductName, "fishcome")
	info.Set(version.LangDefault, version.FileDescription, "鱼来")
	info.Set(version.LangDefault, version.OriginalFilename, filepath.Base(launcher))
	resources.SetVersionInfo(info)

	dst, err := os.Create(launcher)
	if err != nil {
		return err
	}
	return errors.Join(resources.WriteToEXE(dst, src), dst.Close())
}

func writeArchive(archive, launcher, webRoot string) error {
	dst, err := os.Create(archive)
	if err != nil {
		return err
	}
	return errors.Join(writeEntries(dst, launcher, webRoot), dst.Close())
}

func writeEntries(dst io.Writer, launcher, webRoot string) (err error) {
	priv, err := signingKey()
	if err != nil {
		return err
	}
	pkg := zip.NewWriter(dst)
	defer func() { err = errors.Join(err, pkg.Close()) }()

	zipEpoch := time.Date(1980, time.January, 1, 0, 0, 0, 0, time.UTC)
	addFile := func(name, path string, mode fs.FileMode) error {
		src, err := os.Open(path)
		if err != nil {
			return err
		}
		defer src.Close()
		header := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: zipEpoch}
		header.SetMode(mode)
		entry, err := pkg.CreateHeader(header)
		if err != nil {
			return err
		}
		_, err = io.Copy(entry, src)
		return err
	}
	addBytes := func(name string, payload []byte, mode fs.FileMode) error {
		header := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: zipEpoch}
		header.SetMode(mode)
		entry, err := pkg.CreateHeader(header)
		if err != nil {
			return err
		}
		_, err = entry.Write(payload)
		return err
	}
	if err := addFile(filepath.Base(launcher), launcher, 0755); err != nil {
		return err
	}
	relPaths, err := releasePaths(webRoot)
	if err != nil {
		return err
	}
	for _, name := range relPaths {
		if err := addFile("www/"+name, filepath.Join(webRoot, filepath.FromSlash(name)), 0644); err != nil {
			return err
		}
	}
	if priv != nil {
		sig, err := signRelease(launcher, webRoot, relPaths, priv)
		if err != nil {
			return err
		}
		if err := addBytes("www/release.sig", sig, 0644); err != nil {
			return err
		}
		if sigOut := strings.TrimSpace(os.Getenv("RELEASE_SIG_OUT")); sigOut != "" {
			if err := os.WriteFile(sigOut, sig, 0644); err != nil {
				return err
			}
		}
	}
	return nil
}

func releasePaths(webRoot string) ([]string, error) {
	var paths []string
	err := fs.WalkDir(os.DirFS(webRoot), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("网页资源必须是常规文件：%s", name)
		}
		if !strings.EqualFold("www/"+name, "www/release.sig") {
			paths = append(paths, name)
		}
		return nil
	})
	slices.Sort(paths)
	return paths, err
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func signingKey() (ed25519.PrivateKey, error) {
	keyHex, pubHex := strings.TrimSpace(os.Getenv("RELEASE_SIGNING_KEY")), strings.TrimSpace(os.Getenv("RELEASE_PUBLIC_KEY"))
	if keyHex == "" && pubHex == "" {
		return nil, nil
	}
	if keyHex == "" || pubHex == "" {
		return nil, errors.New("RELEASE_SIGNING_KEY and RELEASE_PUBLIC_KEY must both be set, or both be empty")
	}
	raw, err := hex.DecodeString(keyHex)
	if err != nil || (len(raw) != ed25519.SeedSize && len(raw) != ed25519.PrivateKeySize) {
		return nil, errors.New("invalid RELEASE_SIGNING_KEY (expected 32-byte seed or 64-byte Ed25519 private key in hex)")
	}
	priv := ed25519.NewKeyFromSeed(raw[:ed25519.SeedSize])
	pub, err := hex.DecodeString(pubHex)
	if err != nil || !bytes.Equal(pub, priv.Public().(ed25519.PublicKey)) || (len(raw) == ed25519.PrivateKeySize && !bytes.Equal(raw, priv)) {
		return nil, errors.New("RELEASE_SIGNING_KEY does not match RELEASE_PUBLIC_KEY")
	}
	return priv, nil
}

func releaseDigest(launcher, webRoot string, relPaths []string) ([]byte, error) {
	exeHash, err := hashFile(launcher)
	if err != nil {
		return nil, err
	}
	manifest := sha256.New()
	manifest.Write([]byte("exe\x00" + exeHash + "\n"))
	for _, rel := range relPaths {
		fh, err := hashFile(filepath.Join(webRoot, filepath.FromSlash(rel)))
		if err != nil {
			return nil, err
		}
		manifest.Write([]byte("www/" + rel + "\x00" + fh + "\n"))
	}
	return manifest.Sum(nil), nil
}

func signRelease(launcher, webRoot string, relPaths []string, priv ed25519.PrivateKey) ([]byte, error) {
	digest, err := releaseDigest(launcher, webRoot, relPaths)
	if err != nil {
		return nil, err
	}
	return []byte(hex.EncodeToString(ed25519.Sign(priv, digest)) + "\n"), nil
}

func verifyRelease(launcher, webRoot, pubHex string) error {
	pub, err := hex.DecodeString(strings.TrimSpace(pubHex))
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return errors.New("invalid RELEASE_PUBLIC_KEY")
	}
	raw, err := os.ReadFile(filepath.Join(webRoot, "release.sig"))
	if err != nil {
		return fmt.Errorf("read release.sig: %w", err)
	}
	sig, err := hex.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errors.New("invalid Ed25519 signature format")
	}
	paths, err := releasePaths(webRoot)
	if err != nil {
		return err
	}
	digest, err := releaseDigest(launcher, webRoot, paths)
	if err != nil {
		return err
	}
	if !ed25519.Verify(ed25519.PublicKey(pub), digest, sig) {
		return errors.New("release signature verification failed")
	}
	return nil
}
