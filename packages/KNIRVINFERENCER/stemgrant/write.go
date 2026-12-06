package stemgrant

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// GrantRecordFile is the file name of the owner-signed grant record inside a
// Stem's DVE metadata directory. The evidence bundle stays beside it, in the
// same Stem directory; this helper never touches the evidence files.
const GrantRecordFile = "stem_grant.json"

// WriteOwnerGrant writes an owner-signed grant record into metadataDir. The
// record is verified with VerifyStoredGrant before anything touches disk, so an
// unsigned, Stem-edited or wrong-signer update leaves the directory unchanged.
// The write goes to a temp file in the same directory and is renamed into place.
func WriteOwnerGrant(metadataDir string, rec Record, ownerPub []byte, chainID string, now time.Time) error {
	if err := VerifyStoredGrant(rec, ownerPub, chainID, now); err != nil {
		return err
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return fmt.Errorf("stemgrant: encode record: %w", err)
	}
	tmp, err := os.CreateTemp(metadataDir, ".stem_grant-*.tmp")
	if err != nil {
		return fmt.Errorf("stemgrant: temp file: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return fmt.Errorf("stemgrant: write temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("stemgrant: close temp: %w", err)
	}
	if err := os.Rename(tmpName, filepath.Join(metadataDir, GrantRecordFile)); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("stemgrant: install record: %w", err)
	}
	return nil
}

// ReadStoredGrant loads the grant record from metadataDir and verifies it. A
// record that fails VerifyStoredGrant is returned with its error, not as valid.
func ReadStoredGrant(metadataDir string, ownerPub []byte, chainID string, now time.Time) (Record, error) {
	data, err := os.ReadFile(filepath.Join(metadataDir, GrantRecordFile))
	if err != nil {
		return Record{}, fmt.Errorf("stemgrant: read record: %w", err)
	}
	var rec Record
	if err := json.Unmarshal(data, &rec); err != nil {
		return Record{}, fmt.Errorf("stemgrant: decode record: %w", err)
	}
	if err := VerifyStoredGrant(rec, ownerPub, chainID, now); err != nil {
		return Record{}, err
	}
	return rec, nil
}

// MountGrant is the mount action (Q423): the only way a Stem's grant changes is
// an owner-signed grant update. It is WriteOwnerGrant under the mount name, so
// the same verification gates it; no Stem-side path writes the record.
func MountGrant(metadataDir string, update Record, ownerPub []byte, chainID string, now time.Time) error {
	return WriteOwnerGrant(metadataDir, update, ownerPub, chainID, now)
}
