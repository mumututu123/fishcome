package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestArchiveRejectsInconsistentSigningKeys(t *testing.T) {
	root := t.TempDir()
	exe := filepath.Join(root, "fishcome")
	web := filepath.Join(root, "www")
	if err := os.Mkdir(web, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	seed := bytes.Repeat([]byte{1}, ed25519.SeedSize)
	public := ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
	other := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{2}, ed25519.SeedSize)).Public().(ed25519.PublicKey)
	for _, tc := range []struct {
		name, private, public string
		valid                 bool
	}{
		{"unsigned", "", "", true},
		{"matching", hex.EncodeToString(seed), hex.EncodeToString(public), true},
		{"matching expanded key", hex.EncodeToString(ed25519.NewKeyFromSeed(seed)), hex.EncodeToString(public), true},
		{"private only", hex.EncodeToString(seed), "", false},
		{"public only", "", hex.EncodeToString(public), false},
		{"mismatch", hex.EncodeToString(seed), hex.EncodeToString(other), false},
		{"invalid expanded private", hex.EncodeToString(append(append([]byte{}, seed...), other...)), hex.EncodeToString(other), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("RELEASE_SIGNING_KEY", tc.private)
			t.Setenv("RELEASE_PUBLIC_KEY", tc.public)
			t.Setenv("RELEASE_SIG_OUT", "")
			var output bytes.Buffer
			if err := writeEntries(&output, exe, web); (err == nil) != tc.valid {
				t.Fatalf("valid=%v, error=%v", tc.valid, err)
			}
			if !tc.valid && output.Len() != 0 {
				t.Fatal("invalid signing configuration wrote archive data")
			}
		})
	}
}

func TestVerifyExtractedRelease(t *testing.T) {
	root := t.TempDir()
	exe := filepath.Join(root, "fishcome")
	web := filepath.Join(root, "www")
	if err := os.Mkdir(web, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("launcher"), 0600); err != nil {
		t.Fatal(err)
	}
	asset := filepath.Join(web, "app.js")
	if err := os.WriteFile(asset, []byte("asset"), 0600); err != nil {
		t.Fatal(err)
	}
	seed := bytes.Repeat([]byte{3}, ed25519.SeedSize)
	public := hex.EncodeToString(ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey))
	wrong := hex.EncodeToString(ed25519.NewKeyFromSeed(bytes.Repeat([]byte{4}, ed25519.SeedSize)).Public().(ed25519.PublicKey))
	sig, err := signRelease(exe, web, []string{"app.js"}, ed25519.NewKeyFromSeed(seed))
	if err != nil {
		t.Fatal(err)
	}
	sigPath := filepath.Join(web, "release.sig")
	if err := os.WriteFile(sigPath, sig, 0600); err != nil {
		t.Fatal(err)
	}
	if err := verifyRelease(exe, web, public); err != nil {
		t.Fatal(err)
	}
	if err := verifyRelease(exe, web, wrong); err == nil {
		t.Fatal("wrong public key accepted")
	}
	if err := os.WriteFile(asset, []byte("asseT"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := verifyRelease(exe, web, public); err == nil {
		t.Fatal("modified resource accepted")
	}
	if err := os.WriteFile(asset, []byte("asset"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("launcheR"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := verifyRelease(exe, web, public); err == nil {
		t.Fatal("modified launcher accepted")
	}
	if err := os.WriteFile(exe, []byte("launcher"), 0600); err != nil {
		t.Fatal(err)
	}
	invalidSig := append([]byte(nil), sig...)
	if invalidSig[0] == '0' {
		invalidSig[0] = '1'
	} else {
		invalidSig[0] = '0'
	}
	if err := os.WriteFile(sigPath, invalidSig, 0600); err != nil {
		t.Fatal(err)
	}
	if err := verifyRelease(exe, web, public); err == nil {
		t.Fatal("incorrect signature accepted")
	}
	if err := os.Remove(sigPath); err != nil {
		t.Fatal(err)
	}
	if err := verifyRelease(exe, web, public); err == nil {
		t.Fatal("missing signature accepted")
	}
}
