package profile

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sync"

	fishcrypto "fishcome/internal/crypto"
	"fishcome/internal/store"
)

// ResolveDataRoot isolates non-default ports unless an explicit data directory
// was supplied by the caller.
func ResolveDataRoot(override string, port int) (string, error) {
	if override != "" {
		return override, nil
	}
	var root string
	if runtime.GOOS == "windows" {
		base := os.Getenv("LOCALAPPDATA")
		if base == "" {
			var err error
			base, err = os.UserConfigDir()
			if err != nil {
				return "", err
			}
		}
		root = filepath.Join(base, "Fishcome")
	} else {
		base := os.Getenv("XDG_DATA_HOME")
		if base == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", err
			}
			base = filepath.Join(home, ".local", "share")
		}
		root = filepath.Join(base, "fishcome")
	}
	if port != 0 && port != 39241 {
		root = filepath.Join(root, fmt.Sprintf("port-%d", port))
	}
	return root, nil
}

var ErrProfileLocked = errors.New("profile already locked")
var validProfileID = regexp.MustCompile("^[a-zA-Z0-9_-]{1,64}$")

type Manager struct {
	DataRoot string
}

func NewManager(dataRoot string) *Manager { return &Manager{DataRoot: dataRoot} }

type Identity struct {
	Nick         string          `json:"nick"`
	Pub          fishcrypto.JWK  `json:"pub"`
	Secret       fishcrypto.JWK  `json:"secret"`
	Actor        string          `json:"actor"`
	Remainder    float64         `json:"remainder"`
	Serial       int64           `json:"serial"`
	Registration json.RawMessage `json:"registration,omitempty"`
	LifeSeenAt   int64           `json:"lifeSeenAt,omitempty"`
}

type ProfileSummary struct {
	ProfileID string `json:"profileId"`
	Actor     string `json:"actor"`
	Nick      string `json:"nick"`
	UpdatedAt int64  `json:"updatedAt"`
	HasWorld  bool   `json:"hasWorld"`
	Claimed   bool   `json:"claimed"`
	Migrated  bool   `json:"migrated"`
}

// The account metadata and imported checkpoint form one atomic record. Keeping
// them in identity.json avoids a two-file commit that could expose a new
// identity with the old checkpoint (or vice versa) after a crash. The store
// owns the WAL, native simulation snapshots, and content-addressed archives.
type profileState struct {
	Identity   json.RawMessage `json:"identity"`
	Histories  json.RawMessage `json:"histories"`
	Known      json.RawMessage `json:"known"`
	Checkpoint json.RawMessage `json:"checkpoint,omitempty"`
}

// Keep browser JSON member bytes intact, including signed records, and avoid
// allocating a second copy of potentially large metadata just to serialize it.
func (s profileState) jsonFields() [][]byte {
	parts := [][]byte{
		[]byte(`"identity":`), s.Identity,
		[]byte(`,"histories":`), s.Histories,
		[]byte(`,"known":`), s.Known,
	}
	if len(s.Checkpoint) > 0 {
		parts = append(parts, []byte(`,"checkpoint":`), s.Checkpoint)
	}
	return parts
}

type Profile struct {
	ID    string
	Dir   string
	Store *store.Store
	mu    sync.Mutex
	lock  *os.File
	state profileState
}

func (m *Manager) OpenProfile(profileID string) (*Profile, error) {
	if !validProfileID.MatchString(profileID) {
		return nil, fmt.Errorf("invalid profile ID: %q", profileID)
	}
	dir := filepath.Join(m.DataRoot, "profiles", profileID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "profile.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := lockFile(lock); err != nil {
		lock.Close()
		return nil, err
	}
	p := &Profile{ID: profileID, Dir: dir, lock: lock}
	state, err := readState(dir)
	if err == nil {
		p.state = state
	} else if !errors.Is(err, os.ErrNotExist) {
		p.Close()
		return nil, err
	}
	p.Store, err = store.Open(dir)
	if err != nil {
		p.Close()
		return nil, err
	}
	return p, nil
}

func readState(dir string) (profileState, error) {
	var s profileState
	raw, err := os.ReadFile(filepath.Join(dir, "identity.json"))
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return s, err
	}
	if _, err := decodeIdentity(s.Identity); err != nil {
		return s, err
	}
	return s, nil
}

func decodeIdentity(raw []byte) (Identity, error) {
	var id Identity
	if err := json.Unmarshal(raw, &id); err != nil {
		return id, err
	}
	actor, err := fishcrypto.ActorID(id.Pub)
	if err != nil || actor != id.Actor {
		return id, errors.New("identity actor does not match public key")
	}
	priv, err := fishcrypto.ParsePrivateKeyJWK(id.Secret)
	if err != nil {
		return id, err
	}
	pub, err := fishcrypto.ParsePublicKeyJWK(id.Pub)
	if err != nil {
		return id, err
	}
	message := []byte("tide-backup-1 identity verification")
	sig, err := fishcrypto.SignRaw(priv, message)
	if err != nil {
		return id, err
	}
	if !fishcrypto.VerifyRaw(pub, message, sig) {
		return id, errors.New("identity private key does not match public key")
	}
	return id, nil
}

func (m *Manager) ListLocalProfiles() ([]ProfileSummary, error) {
	dir := filepath.Join(m.DataRoot, "profiles")
	out := make([]ProfileSummary, 0)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() || !validProfileID.MatchString(entry.Name()) {
			continue
		}
		profileDir := filepath.Join(dir, entry.Name())
		state, err := readState(profileDir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var id Identity
		if err := json.Unmarshal(state.Identity, &id); err != nil {
			return nil, err
		}
		info, err := os.Stat(filepath.Join(profileDir, "identity.json"))
		if err != nil {
			return nil, err
		}
		hasWorld := len(state.Checkpoint) > 0
		if !hasWorld {
			if st, err := os.Stat(filepath.Join(profileDir, "snapshot.bin")); err == nil && st.Size() > 0 {
				hasWorld = true
			}
		}
		_, claimedErr := os.Stat(filepath.Join(profileDir, "browser-bound"))
		_, migratedErr := os.Stat(filepath.Join(profileDir, "migrated.json"))
		out = append(out, ProfileSummary{
			ProfileID: entry.Name(),
			Actor:     id.Actor,
			Nick:      id.Nick,
			UpdatedAt: info.ModTime().UnixMilli(),
			HasWorld:  hasWorld,
			Claimed:   claimedErr == nil,
			Migrated:  migratedErr == nil,
		})
	}
	return out, nil
}

func (p *Profile) MarkClaimed() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lock == nil {
		return os.ErrClosed
	}
	marker := filepath.Join(p.Dir, "browser-bound")
	if _, err := os.Stat(marker); err == nil {
		return nil
	}
	f, err := os.OpenFile(marker, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	return f.Close()
}

func (p *Profile) SaveIdentity(identity Identity) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lock == nil {
		return os.ErrClosed
	}
	raw, err := json.Marshal(identity)
	if err != nil {
		return err
	}
	if _, err := decodeIdentity(raw); err != nil {
		return err
	}
	next := p.state
	next.Identity = raw
	_, err = p.saveState(next)
	return err
}

func (p *Profile) LoadIdentity() (Identity, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lock == nil {
		return Identity{}, os.ErrClosed
	}
	if len(p.state.Identity) == 0 {
		return Identity{}, os.ErrNotExist
	}
	return decodeIdentity(p.state.Identity)
}

func (p *Profile) saveState(next profileState) (bool, error) {
	if len(next.Histories) == 0 {
		next.Histories = json.RawMessage("{}")
	}
	if len(next.Known) == 0 {
		next.Known = json.RawMessage("[]")
	}
	parts := append([][]byte{[]byte("{")}, next.jsonFields()...)
	parts = append(parts, []byte("}"))
	replaced, err := atomicWrite(filepath.Join(p.Dir, "identity.json"), 0600, parts...)
	if replaced {
		p.state = next
	}
	return replaced, err
}

func (p *Profile) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lock == nil {
		return nil
	}
	var err error
	if p.Store != nil {
		err = p.Store.Close()
	}
	err = errors.Join(err, unlockFile(p.lock), p.lock.Close())
	p.lock = nil
	return err
}

// The boolean reports whether replacement occurred, even if the subsequent
// directory sync failed. Callers must not roll back referenced archive blobs
// after that commit point.
func atomicWrite(path string, mode os.FileMode, parts ...[]byte) (bool, error) {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".profile-*.tmp")
	if err != nil {
		return false, err
	}
	defer func() {
		if mode&0200 == 0 {
			_ = os.Chmod(f.Name(), 0600)
		}
		_ = os.Remove(f.Name())
	}()
	for _, part := range parts {
		if _, err = f.Write(part); err != nil {
			f.Close()
			return false, err
		}
	}
	if err = f.Chmod(mode); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return false, err
	}
	// On Windows a read-only target cannot be replaced. Make it writable
	// only after the replacement is fully synced and ready to publish.
	readOnlyTarget := runtime.GOOS == "windows" && mode&0200 == 0
	if readOnlyTarget {
		if err := os.Chmod(path, 0600); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	if err := replaceFile(f.Name(), path); err != nil {
		if readOnlyTarget {
			_ = os.Chmod(path, 0400)
		}
		return false, err
	}
	return true, syncDir(dir)
}
