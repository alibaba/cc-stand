//go:build windows

package pi

import "errors"

func execResume(sessionConfig, string, []string) error {
	return errors.New("pi: Windows terminal resume is unsupported")
}
