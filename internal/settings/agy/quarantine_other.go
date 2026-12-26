//go:build !darwin

package agy

func removeQuarantine(string) error {
	return nil
}
