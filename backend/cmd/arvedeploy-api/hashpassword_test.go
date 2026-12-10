package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/arvedeploy/arvedeploy/internal/crypto"
)

func TestHashPasswordCommand(t *testing.T) {
	var out bytes.Buffer
	if err := hashPasswordCommand(strings.NewReader("correct horse battery\n"), &out); err != nil {
		t.Fatal(err)
	}
	hash := strings.TrimSpace(out.String())
	if !crypto.VerifyPassword("correct horse battery", hash) {
		t.Fatalf("hash does not verify: %q", hash)
	}
	if err := hashPasswordCommand(strings.NewReader("short\n"), &out); err == nil {
		t.Fatal("short passwords must be rejected")
	}
}
