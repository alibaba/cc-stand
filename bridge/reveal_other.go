//go:build !windows

package bridge

import "errors"

func revealInExplorer(string) error {
	return errors.New("explorer is only available on Windows")
}
