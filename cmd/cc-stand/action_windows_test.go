package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReplyLossyStdinDoesNotPost(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "draft_created"})
	}))
	defer srv.Close()

	t.Setenv("CC_STAND_ALLOW_LOSSY_STDIN", "")
	cfgPath := writeExecuteTestConfig(t, srv.URL)
	err := runReplyCommand([]string{"-config", cfgPath, "-stdin", "item-lossy"}, strings.NewReader("????????"), io.Discard)
	if err == nil || requests != 0 {
		t.Fatalf("lossy reply err = %v, requests = %d; want an error and 0 requests", err, requests)
	}
}

func TestReplyInvalidUTF8StdinDoesNotPost(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "draft_created"})
	}))
	defer srv.Close()

	cfgPath := writeExecuteTestConfig(t, srv.URL)
	err := runReplyCommand([]string{"-config", cfgPath, "-stdin", "item-invalid-utf8"}, bytes.NewReader([]byte{0xd6, 0xd0, 0xce, 0xc4}), io.Discard)
	if err == nil || requests != 0 {
		t.Fatalf("invalid UTF-8 reply err = %v, requests = %d; want an error and 0 requests", err, requests)
	}
}
