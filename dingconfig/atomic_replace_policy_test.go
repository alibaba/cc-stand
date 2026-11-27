package dingconfig

import (
	"errors"
	"testing"
)

type fakeAtomicSecurityBackend struct {
	exists       bool
	existsErr    error
	secureErr    error
	replaceErr   error
	moveErr      error
	descriptors  []string
	replaceFlags []uint32
	moved        bool
}

func (f *fakeAtomicSecurityBackend) targetExists(string) (bool, error) {
	return f.exists, f.existsErr
}
func (f *fakeAtomicSecurityBackend) securePrivate(string) error { return f.secureErr }
func (f *fakeAtomicSecurityBackend) securityDescriptor(string) (string, error) {
	if len(f.descriptors) == 0 {
		return "", errors.New("unexpected descriptor read")
	}
	value := f.descriptors[0]
	f.descriptors = f.descriptors[1:]
	return value, nil
}
func (f *fakeAtomicSecurityBackend) replaceExisting(_, _ string, flags uint32) error {
	f.replaceFlags = append(f.replaceFlags, flags)
	return f.replaceErr
}
func (f *fakeAtomicSecurityBackend) moveNew(_, _ string) error {
	f.moved = true
	return f.moveErr
}

func TestAtomicReplaceExistingFailsClosedOnACLMergeOrChange(t *testing.T) {
	mergeErr := errors.New("acl merge failed")
	failed := &fakeAtomicSecurityBackend{
		exists: true, replaceErr: mergeErr, descriptors: []string{"source-private", "target-private"},
	}
	if err := atomicReplaceWithSecurity(failed, "source", "target"); !errors.Is(err, mergeErr) {
		t.Fatalf("merge error = %v, want %v", err, mergeErr)
	}
	if len(failed.replaceFlags) != 1 || failed.replaceFlags[0] != 0 || windowsReplaceFileFlags != 0 {
		t.Fatalf("ReplaceFileW flags = %#v, want exactly zero", failed.replaceFlags)
	}

	changed := &fakeAtomicSecurityBackend{
		exists: true, descriptors: []string{"source-private", "target-private", "broadened"},
	}
	if err := atomicReplaceWithSecurity(changed, "source", "target"); err == nil {
		t.Fatal("replacement with a changed target DACL was accepted")
	}
}

func TestAtomicReplaceNewRequiresPrivateSourceDACLToSurviveMove(t *testing.T) {
	backend := &fakeAtomicSecurityBackend{
		descriptors: []string{"current-user-and-system", "current-user-and-system"},
	}
	if err := atomicReplaceWithSecurity(backend, "source", "target"); err != nil {
		t.Fatal(err)
	}
	if !backend.moved {
		t.Fatal("new target was not installed")
	}
}
