package dingconfig

import "fmt"

// ReplaceFileW has no write-through flag. Zero deliberately leaves
// REPLACEFILE_IGNORE_MERGE_ERRORS disabled so an ACL merge failure aborts.
const windowsReplaceFileFlags uint32 = 0

type atomicReplaceSecurityBackend interface {
	targetExists(path string) (bool, error)
	securePrivate(path string) error
	securityDescriptor(path string) (string, error)
	replaceExisting(source, target string, flags uint32) error
	moveNew(source, target string) error
}

func atomicReplaceWithSecurity(backend atomicReplaceSecurityBackend, source, target string) error {
	if err := backend.securePrivate(source); err != nil {
		return fmt.Errorf("secure atomic source: %w", err)
	}
	sourceSecurity, err := backend.securityDescriptor(source)
	if err != nil {
		return fmt.Errorf("read atomic source security: %w", err)
	}
	exists, err := backend.targetExists(target)
	if err != nil {
		return err
	}
	if !exists {
		if err := backend.moveNew(source, target); err != nil {
			return err
		}
		targetSecurity, err := backend.securityDescriptor(target)
		if err != nil {
			return fmt.Errorf("verify new target security: %w", err)
		}
		return verifyAtomicSecurityPreserved(sourceSecurity, targetSecurity)
	}
	targetSecurity, err := backend.securityDescriptor(target)
	if err != nil {
		return fmt.Errorf("read existing target security: %w", err)
	}
	if err := backend.replaceExisting(source, target, windowsReplaceFileFlags); err != nil {
		return err
	}
	replacedSecurity, err := backend.securityDescriptor(target)
	if err != nil {
		return fmt.Errorf("verify replaced target security: %w", err)
	}
	return verifyAtomicSecurityPreserved(targetSecurity, replacedSecurity)
}

func verifyAtomicSecurityPreserved(before, after string) error {
	if before == "" || after == "" || before != after {
		return fmt.Errorf("atomic replacement changed or lost the private security descriptor")
	}
	return nil
}
