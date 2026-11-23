package evidence

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

const ontologyVersionsFile = "ontology_versions.json"

// loadOntologyVersions fails closed. A file that is unreadable or does not parse is an
// error, not "no versions": SetOntologyVersion rewrites the whole file, so an empty
// map here would erase every tenant's current version.
func (ix *Index) loadOntologyVersions() error {
	p := filepath.Join(ix.dir, ontologyVersionsFile)
	b, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		ix.ontVer = map[string]string{}
		return nil
	}
	if err != nil {
		return fmt.Errorf("evidence: cannot read %s: %w", p, err)
	}
	m := map[string]string{}
	if err := json.Unmarshal(b, &m); err != nil {
		return fmt.Errorf("evidence: %s does not parse, refusing to open (it would be overwritten): %w", p, err)
	}
	ix.ontVer = m
	return nil
}

// SetOntologyVersion makes version the current ontology version for tenant. Ontology
// spans of any other revision stop being returned, so replacing an ontology retires
// its old facts at once without rewriting immutable segments. The mapping is
// persisted next to the index.
func (ix *Index) SetOntologyVersion(tenant, version string) error {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	next := map[string]string{}
	for k, v := range ix.ontVer {
		next[k] = v
	}
	if version == "" {
		delete(next, tenant)
	} else {
		next[tenant] = version
	}
	b, _ := json.MarshalIndent(next, "", " ")
	if err := writeFileAtomic(filepath.Join(ix.dir, ontologyVersionsFile), b); err != nil {
		return err
	}
	ix.ontVer = next
	return nil
}

// OntologyVersion is the tenant's current ontology version ("" when none is loaded).
func (ix *Index) OntologyVersion(tenant string) string {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return ix.ontVer[tenant]
}
