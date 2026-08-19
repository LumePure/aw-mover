package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestVersionAndUnknownCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := Run(context.Background(), []string{"version"}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(stdout.String()) != Version {
		t.Fatalf("version output=%q", stdout.String())
	}
	if err := Run(context.Background(), []string{"unknown"}, &stdout, &stderr); err == nil {
		t.Fatal("expected unknown command error")
	}
}
