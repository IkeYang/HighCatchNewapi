package conversationrecovery

import (
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
)

var digestName = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Blob files are immutable and deduplicated. The manifest only contains hashes,
// chain links, counters and expiry times; SSE chunks never trigger disk writes.
func (s *Store) save() error {
	if s.cfg.Path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Join(s.cfg.Path, "blobs"), 0700); err != nil {
		return errors.New("conversation recovery directory unavailable")
	}
	for _, dir := range []string{s.cfg.Path, filepath.Join(s.cfg.Path, "blobs")} {
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("conversation recovery directory invalid")
		}
		if err := os.Chmod(dir, 0700); err != nil {
			return errors.New("conversation recovery directory permissions failed")
		}
	}
	for id, data := range s.blobs {
		path := filepath.Join(s.cfg.Path, "blobs", id+".gz")
		if _, err := os.Stat(path); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			return errors.New("conversation recovery blob unavailable")
		}
		if err := writeCompressed(path, data); err != nil {
			return err
		}
	}
	manifest, err := common.Marshal(s.state)
	if err != nil {
		return errors.New("conversation recovery manifest encoding failed")
	}
	if err = writeCompressed(filepath.Join(s.cfg.Path, "manifest.gz"), manifest); err != nil {
		return err
	}
	files, err := os.ReadDir(filepath.Join(s.cfg.Path, "blobs"))
	if err != nil {
		return errors.New("conversation recovery directory unreadable")
	}
	for _, entry := range files {
		name := entry.Name()
		if entry.IsDir() || len(name) != 67 || name[64:] != ".gz" || !digestName.MatchString(name[:64]) {
			continue
		}
		if _, keep := s.blobs[name[:64]]; !keep {
			if err := os.Remove(filepath.Join(s.cfg.Path, "blobs", name)); err != nil {
				return errors.New("conversation recovery cleanup failed")
			}
		}
	}
	return nil
}

func writeCompressed(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".recovery-*")
	if err != nil {
		return errors.New("conversation recovery write failed")
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err = f.Chmod(0600); err != nil {
		f.Close()
		return errors.New("conversation recovery permissions failed")
	}
	w := gzip.NewWriter(f)
	if _, err = w.Write(data); err == nil {
		err = w.Close()
	} else {
		w.Close()
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return errors.New("conversation recovery write failed")
	}
	if err = os.Rename(tmp, path); err != nil {
		return errors.New("conversation recovery commit failed")
	}
	return nil
}

func readCompressed(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r, err := gzip.NewReader(f)
	if err != nil {
		return nil, errors.New("conversation recovery data invalid")
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || int64(len(b)) > limit {
		return nil, errors.New("conversation recovery data exceeds limit")
	}
	return b, nil
}

func (s *Store) load() error {
	if s.cfg.Path == "" {
		return nil
	}
	if info, err := os.Lstat(s.cfg.Path); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("conversation recovery directory invalid")
		}
	} else if !os.IsNotExist(err) {
		return errors.New("conversation recovery directory unavailable")
	}
	for _, dir := range []string{s.cfg.Path, filepath.Join(s.cfg.Path, "blobs")} {
		entries, err := os.ReadDir(dir)
		if err != nil && !os.IsNotExist(err) {
			return errors.New("conversation recovery directory unreadable")
		}
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasPrefix(entry.Name(), ".recovery-") {
				if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
					return errors.New("conversation recovery temporary cleanup failed")
				}
			}
		}
	}
	manifest, err := readCompressed(filepath.Join(s.cfg.Path, "manifest.gz"), s.cfg.MaxBytes)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return errors.New("conversation recovery manifest unreadable")
	}
	var state diskState
	if common.Unmarshal(manifest, &state) != nil || state.Version != 1 || state.Nodes == nil || state.Checkpoints == nil || state.Sizes == nil || state.Turns == nil {
		return errors.New("conversation recovery manifest invalid")
	}
	var total int64
	for id, size := range state.Sizes {
		if !digestName.MatchString(id) || size < 0 || size > s.cfg.MaxTurnBytes {
			return errors.New("conversation recovery blob invalid")
		}
		total += int64(size) + 96
		if total > s.cfg.MaxBytes {
			return ErrCapacity
		}
		b, err := readCompressed(filepath.Join(s.cfg.Path, "blobs", id+".gz"), int64(size))
		if err != nil || len(b) != size {
			return errors.New("conversation recovery blob unreadable")
		}
		s.blobs[id] = b
	}
	s.state = state
	// Verify every referenced chain and parameter blob before accepting state.
	for _, t := range state.Turns {
		if t == nil || !digestName.MatchString(t.Scope) || t.Attempts < 0 || t.Attempts > s.cfg.MaxAttempts || (s.blobs[t.Params] == nil && !((t.Blocked || t.Migration) && t.Params == "" && t.Head == "")) {
			return errors.New("conversation recovery turn invalid")
		}
		for id, identity := range t.Identities {
			if id <= 0 || !digestName.MatchString(identity) {
				return errors.New("conversation recovery producer identity invalid")
			}
		}
		count := 0
		for id, n := range t.ChannelAttempts {
			if id <= 0 || n <= 0 || n > t.Attempts {
				return errors.New("conversation recovery channel budget invalid")
			}
			count += n
		}
		if count > t.Attempts || t.LastChannel < 0 || t.Switches < 0 || t.Switches > t.Attempts || t.FirstAttempt < 0 || t.FirstAttempt > s.cfg.Now().Add(time.Minute).UnixNano() {
			return errors.New("conversation recovery retry history invalid")
		}
		if _, err := s.items(t.Head); err != nil {
			return err
		}
		if t.Params != "" && hash(t.Scope, string(s.blobs[t.Params])) != t.Params {
			return errors.New("conversation recovery blob integrity failed")
		}
		if err := s.verifyChain(t.Scope, t.Head); err != nil {
			return err
		}
		if t.Running {
			t.Blocked = true
			t.Retryable = false
			t.Running = false
		}
	}
	for _, cp := range state.Checkpoints {
		if _, err := s.items(cp.Head); err != nil {
			return err
		}
		if !digestName.MatchString(cp.Scope) || cp.Identity != "" && !digestName.MatchString(cp.Identity) {
			return errors.New("conversation recovery checkpoint invalid")
		}
		if err := s.verifyChain(cp.Scope, cp.Head); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) verifyChain(scope, head string) error {
	for head != "" {
		n, ok := s.state.Nodes[head]
		if !ok || hash(scope, n.Parent, n.Blob) != head || hash(scope, string(s.blobs[n.Blob])) != n.Blob {
			return errors.New("conversation recovery checkpoint integrity failed")
		}
		head = n.Parent
	}
	return nil
}

// Prune is safe to run periodically even when the gateway receives no traffic.
func (s *Store) Prune() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	s.prune("")
	return s.save()
}

// Stats is aggregate-only: it never reveals a prompt, session key or marker.
type Stats struct {
	Bytes       int64
	Turns       int
	Checkpoints int
	Blobs       int
	Active      int
}

func (s *Store) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Stats{Bytes: s.size(), Turns: len(s.state.Turns), Checkpoints: len(s.state.Checkpoints), Blobs: len(s.blobs), Active: len(s.active)}
}
