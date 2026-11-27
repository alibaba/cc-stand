//go:build !windows

package main

func validateOutboundStdin([]byte) error {
	return nil
}
