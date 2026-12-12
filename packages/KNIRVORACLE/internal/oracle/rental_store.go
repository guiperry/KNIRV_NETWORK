package oracle

import "path/filepath"

// RentalStorePath is the file that holds the persisted lease (rental) records
// (package rental, Q409): <DataDir>/rentals.json. The rental routes open the
// store from here; it is a root-only side file like skill_ownership.json.
func (o *Oracle) RentalStorePath() string {
	return filepath.Join(o.config.DataDir, "rentals.json")
}
