package app

import (
	"path/filepath"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"
)

// attachIdeaStore opens the durable idea store under <homeDir>/data and loads the records
// already there, so ideas survive a restart. T-348 / design §2.3.
func attachIdeaStore(nrv *locator.LocatorSystem, homeDir string) error {
	store, err := locator.NewFileIdeaStore(filepath.Join(homeDir, "data"))
	if err != nil {
		return err
	}
	return nrv.SetIdeaStore(store)
}
