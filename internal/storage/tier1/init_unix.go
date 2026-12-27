//go:build unix

package tier1

import (
	"errors"

	"modernc.org/sqlite"
)

func configureProcess() error {
	var errs []error
	if _, err := sqlite.Fdatasync(true); err != nil && !errors.Is(err, sqlite.ErrFdatasyncUnavailable) {
		errs = append(errs, err)
	}
	if _, err := sqlite.OFDLocking(true); err != nil && !errors.Is(err, sqlite.ErrOFDLockingUnavailable) && !errors.Is(err, sqlite.ErrOFDLockingTooLate) {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
