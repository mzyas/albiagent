//go:build windows

package vault

import (
	"bytes"
	"context"
	"crypto/rand"
	"path/filepath"
	"testing"
)

func TestWindowsDpapiRoundTrip(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dpapiFile := filepath.Join(dir, "master.dpapi")
	p := NewDpapiProtector(dpapiFile)

	if !p.Available(ctx) {
		t.Fatalf("expected Windows DPAPI to be available")
	}

	var master [32]byte
	if _, err := rand.Read(master[:]); err != nil {
		t.Fatal(err)
	}
	if err := p.Save(ctx, master[:]); err != nil {
		t.Fatalf("DPAPI save failed: %v", err)
	}
	loaded, err := p.Load(ctx)
	if err != nil {
		t.Fatalf("DPAPI load failed: %v", err)
	}
	if !bytes.Equal(loaded, master[:]) {
		t.Fatalf("DPAPI round-trip mismatch")
	}

	if err := p.Clear(ctx); err != nil {
		t.Fatal(err)
	}
	afterClear, err := p.Load(ctx)
	if err != nil || afterClear != nil {
		t.Fatalf("expected nil after Clear, got %v err=%v", afterClear, err)
	}
}
