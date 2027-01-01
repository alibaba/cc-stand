package trigger

import (
	"context"
	"errors"
	"testing"
)

func TestErrorAndCheckFailed(t *testing.T) {
	cause := errors.New("raw dws stderr")
	err := CheckFailed(context.Background(), "读取日程失败", cause)
	var public *Error
	if !errors.As(err, &public) {
		t.Fatalf("CheckFailed() = %T, want *Error", err)
	}
	if public.Error() != "读取日程失败" {
		t.Fatalf("Error() = %q, want %q", public.Error(), "读取日程失败")
	}
	if !errors.Is(err, cause) {
		t.Fatalf("Unwrap() did not preserve cause")
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if got := CheckFailed(canceled, "读取日程失败", cause); !errors.Is(got, context.Canceled) {
		t.Fatalf("CheckFailed(canceled) = %v, want context.Canceled", got)
	}
}
