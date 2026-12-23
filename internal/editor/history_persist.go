package editor

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

const (
	historyFileSuffix = ".streambridge-history.enc"
	historyKeySuffix  = ".streambridge-history.key"
	historyPlainLimit = 6 << 20
)

type persistedRevision struct {
	ID    string    `json:"id"`
	Saved time.Time `json:"saved"`
	Raw   []byte    `json:"raw"`
}

func (s *Server) historyPath() string    { return s.path + historyFileSuffix }
func (s *Server) historyKeyPath() string { return s.path + historyKeySuffix }

func (s *Server) historyAssociatedData() []byte {
	path, err := filepath.Abs(s.path)
	if err != nil {
		path = filepath.Clean(s.path)
	}
	return []byte(path)
}

func (s *Server) loadHistory() error {
	path := s.historyPath()
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() < 4+12+16 || info.Size() > historyPlainLimit+64 {
		return errors.New("configuration history file is unavailable or invalid")
	}
	if err := checkPrivateFile(info); err != nil {
		return err
	}
	key, err := s.readHistoryKey(false)
	if err != nil {
		return err
	}
	sealed, err := os.ReadFile(path)
	if err != nil {
		return errors.New("cannot read configuration history")
	}
	if string(sealed[:4]) != "SBH1" {
		return errors.New("configuration history format is invalid")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return errors.New("cannot open configuration history")
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return errors.New("cannot open configuration history")
	}
	nonce := sealed[4 : 4+aead.NonceSize()]
	plain, err := aead.Open(nil, nonce, sealed[4+aead.NonceSize():], s.historyAssociatedData())
	if err != nil || len(plain) > historyPlainLimit {
		return errors.New("configuration history authentication failed")
	}
	var records []persistedRevision
	if err := json.Unmarshal(plain, &records); err != nil || len(records) > 8 {
		return errors.New("configuration history contents are invalid")
	}
	var history []configRevision
	var total int
	for _, item := range records {
		if item.ID == "" || len(item.ID) > 128 || item.Saved.IsZero() || len(item.Raw) > 2<<20 || total > 4<<20-len(item.Raw) {
			return errors.New("configuration history limits are invalid")
		}
		total += len(item.Raw)
		// Revision tokens are keyed with the current editor login code. A new
		// random code after restart must still make old revisions usable.
		history = append(history, configRevision{id: s.revision(item.Raw), saved: item.Saved, raw: item.Raw})
	}
	s.history = history
	return nil
}

func (s *Server) persistHistory() error {
	if len(s.history) == 0 {
		if err := os.Remove(s.historyPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return errors.New("cannot clear configuration history")
		}
		return nil
	}
	records := make([]persistedRevision, 0, len(s.history))
	for _, item := range s.history {
		records = append(records, persistedRevision{ID: item.id, Saved: item.saved, Raw: item.raw})
	}
	plain, err := json.Marshal(records)
	if err != nil || len(plain) > historyPlainLimit {
		return errors.New("configuration history exceeds its storage limit")
	}
	key, err := s.readHistoryKey(true)
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return errors.New("cannot protect configuration history")
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return errors.New("cannot protect configuration history")
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return errors.New("cannot create configuration history nonce")
	}
	sealed := append([]byte("SBH1"), nonce...)
	sealed = aead.Seal(sealed, nonce, plain, s.historyAssociatedData())
	return atomicPrivateWrite(s.historyPath(), sealed)
}

func (s *Server) readHistoryKey(create bool) ([]byte, error) {
	path := s.historyKeyPath()
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) && create {
		key := make([]byte, 32)
		if _, err := io.ReadFull(rand.Reader, key); err != nil {
			return nil, errors.New("cannot create configuration history key")
		}
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			if errors.Is(err, os.ErrExist) {
				return s.readHistoryKey(false)
			}
			return nil, errors.New("cannot create private configuration history key")
		}
		_, writeErr := file.Write(key)
		if writeErr == nil {
			writeErr = file.Sync()
		}
		if closeErr := file.Close(); writeErr == nil {
			writeErr = closeErr
		}
		if writeErr != nil {
			return nil, errors.New("cannot write private configuration history key")
		}
		return key, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() != 32 {
		return nil, errors.New("configuration history key is unavailable or invalid")
	}
	if err := checkPrivateFile(info); err != nil {
		return nil, err
	}
	key, err := os.ReadFile(path)
	if err != nil || len(key) != 32 {
		return nil, errors.New("cannot read private configuration history key")
	}
	return key, nil
}

func checkPrivateFile(info os.FileInfo) error {
	if runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return errors.New("configuration history files must be accessible only to the owner")
	}
	return nil
}

func atomicPrivateWrite(path string, data []byte) error {
	dir := filepath.Dir(path)
	file, err := os.CreateTemp(dir, ".streambridge-history-*")
	if err != nil {
		return fmt.Errorf("create configuration history file: %w", err)
	}
	temporary := file.Name()
	defer os.Remove(temporary)
	if err := file.Chmod(0600); err != nil {
		_ = file.Close()
		return errors.New("cannot restrict configuration history file permissions")
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return errors.New("cannot write configuration history")
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return errors.New("cannot flush configuration history")
	}
	if err := file.Close(); err != nil {
		return errors.New("cannot close configuration history")
	}
	if err := os.Rename(temporary, path); err != nil {
		return errors.New("cannot atomically replace configuration history")
	}
	return nil
}
