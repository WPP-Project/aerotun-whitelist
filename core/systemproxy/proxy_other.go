//go:build !windows

package systemproxy

import "errors"

// Install is available only on Windows.
func Install(string) (func() error, error) {
	return nil, errors.New("system proxy is only available on Windows")
}
