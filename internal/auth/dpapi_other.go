//go:build !windows

package auth

import "fmt"

func dpapiProtect([]byte) ([]byte, error) {
	return nil, fmt.Errorf("DPAPI: %w", errStoreUnavailable)
}

func dpapiUnprotect([]byte) ([]byte, error) {
	return nil, fmt.Errorf("DPAPI: %w", errStoreUnavailable)
}
