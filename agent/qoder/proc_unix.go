//go:build unix

package qoder

import "os"

func isRootUser() bool { return os.Geteuid() == 0 }
