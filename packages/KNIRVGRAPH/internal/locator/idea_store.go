package locator

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	gproto "google.golang.org/protobuf/proto"
)

// Durable idea store (T-348 / T-244 design §2.3). One record per idea, stored under the
// partition ideas/<captured_by_stem_id>/<owner_cortex_id>/<idea_id>.pb. Stem and Cortex
// ids are used as literal path segments: both are validated with ValidIdeaPartitionID
// before they become a path, so an unsafe id is refused and never hashed or rewritten.
// Files are 0600 and partition directories 0700 (owner only).

// IdeaStore persists idea records. Put is called before a record becomes visible in memory.
type IdeaStore interface {
	Put(node *IdeaNode) error
	Load() ([]*IdeaNode, error)
}

const (
	ideaStoreDirMode  os.FileMode = 0o700
	ideaStoreFileMode os.FileMode = 0o600
	ideaRecordSuffix              = ".pb"
)

// FileIdeaStore keeps the partitioned idea records under root/ideas.
type FileIdeaStore struct {
	root string
}

// NewFileIdeaStore creates (or opens) the idea store rooted at dir. The directory is
// created 0700 when missing.
func NewFileIdeaStore(dir string) (*FileIdeaStore, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, fmt.Errorf("idea store directory is required")
	}
	root := filepath.Join(dir, "ideas")
	if err := os.MkdirAll(root, ideaStoreDirMode); err != nil {
		return nil, fmt.Errorf("idea store: %w", err)
	}
	return &FileIdeaStore{root: root}, nil
}

// recordPath returns the partition path for a record, refusing any id that is not path-safe.
func (s *FileIdeaStore) recordPath(stemID, cortexID, ideaID string) (string, error) {
	if !ValidIdeaPartitionID(stemID) || !ValidIdeaPartitionID(cortexID) || !ValidIdeaPartitionID(ideaID) {
		return "", fmt.Errorf("idea store: unsafe partition or idea id")
	}
	return filepath.Join(s.root, stemID, cortexID, ideaID+ideaRecordSuffix), nil
}

// Put writes the record to its partition file. It writes a temp file and renames it, so a
// crash never leaves a half-written record behind.
func (s *FileIdeaStore) Put(node *IdeaNode) error {
	if node == nil {
		return fmt.Errorf("idea store: nil idea")
	}
	path, err := s.recordPath(node.GetCapturedByStemId(), node.GetOwnerCortexId(), node.GetId())
	if err != nil {
		return err
	}
	data, err := gproto.Marshal(node)
	if err != nil {
		return fmt.Errorf("idea store: marshal: %w", err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, ideaStoreDirMode); err != nil {
		return fmt.Errorf("idea store: %w", err)
	}
	if err := os.Chmod(dir, ideaStoreDirMode); err != nil {
		return fmt.Errorf("idea store: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, ideaStoreFileMode); err != nil {
		return fmt.Errorf("idea store: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("idea store: %w", err)
	}
	return nil
}

// Load reads every record back. A record whose stored partition does not match its path
// fails the load: a misplaced record is never silently served to the wrong owner or Stem.
func (s *FileIdeaStore) Load() ([]*IdeaNode, error) {
	var out []*IdeaNode
	err := filepath.WalkDir(s.root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ideaRecordSuffix) {
			return nil
		}
		rel, err := filepath.Rel(s.root, path)
		if err != nil {
			return err
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if len(parts) != 3 {
			return fmt.Errorf("idea store: record outside a partition: %s", rel)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("idea store: %w", err)
		}
		node := &IdeaNode{}
		if err := gproto.Unmarshal(data, node); err != nil {
			return fmt.Errorf("idea store: decode %s: %w", rel, err)
		}
		if node.GetCapturedByStemId() != parts[0] || node.GetOwnerCortexId() != parts[1] ||
			node.GetId()+ideaRecordSuffix != parts[2] {
			return fmt.Errorf("idea store: record %s does not match its partition", rel)
		}
		out = append(out, node)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
