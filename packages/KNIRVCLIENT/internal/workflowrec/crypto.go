package workflowrec

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// ErrDecrypt means a stored recording could not be opened with the store key.
// Recordings written before encryption, or under a replaced key, land here.
var ErrDecrypt = errors.New("workflowrec: recording cannot be decrypted with the store key")

const storeKeySize = 32

// storeKey returns the 256-bit key that seals every recording in dir. With
// create set it generates the key on first save. Without it, a missing key is
// an error, so reads never create one. The key file is owner-only and sits in
// the same directory as the recordings. Part 1 stores the key beside the data:
// this is NOT safe against a stolen folder. See T-1013 (OS keystore key).
// Deleting the key makes every recording unreadable.
func (r *Recorder) storeKey(create bool) ([]byte, error) {
	if r.key != nil {
		return r.key, nil
	}
	p := filepath.Join(r.dir, storeKeyFileName)
	b, err := os.ReadFile(p)
	switch {
	case err == nil:
	case errors.Is(err, fs.ErrNotExist) && create:
		b, err = createStoreKey(p)
		if err != nil {
			return nil, err
		}
	case errors.Is(err, fs.ErrNotExist):
		return nil, ErrDecrypt
	default:
		return nil, err
	}
	if len(b) != storeKeySize {
		return nil, ErrDecrypt
	}
	r.key = b
	return b, nil
}

// createStoreKey writes a new key with O_EXCL. If another writer created it
// first, that key is read back.
func createStoreKey(p string) ([]byte, error) {
	k := make([]byte, storeKeySize)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return os.ReadFile(p)
	}
	if err != nil {
		return nil, err
	}
	if _, err := f.Write(k); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	return k, nil
}

// seal encrypts plain with AES-256-GCM. The random nonce is prepended.
func seal(key, plain []byte) ([]byte, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, plain, nil), nil
}

// open reverses seal. Any tampering or a wrong key returns ErrDecrypt.
func open(key, blob []byte) ([]byte, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	if len(blob) < gcm.NonceSize() {
		return nil, ErrDecrypt
	}
	nonce, body := blob[:gcm.NonceSize()], blob[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, body, nil)
	if err != nil {
		return nil, ErrDecrypt
	}
	return plain, nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
