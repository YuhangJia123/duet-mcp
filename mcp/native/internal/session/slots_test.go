package session

import (
	"errors"
	"testing"
)

func TestSharedSlots(t *testing.T) {
	home := t.TempDir()
	if _, e := Reserve(home, "../bad", 1); e == nil {
		t.Fatal("accepted invalid pool name")
	}
	if _, e := Reserve(home, "codex-primary", 0); e == nil {
		t.Fatal("accepted zero limit")
	}
	if SlotsBusy(home) {
		t.Fatal("empty home reported busy")
	}
	first, e := Reserve(home, "codex-primary", 1)
	if e != nil {
		t.Fatal(e)
	}
	if !SlotsBusy(home) {
		t.Fatal("held slot not reported busy")
	}
	if _, e = Reserve(home, "codex-primary", 1); !errors.Is(e, ErrBusy) {
		t.Fatalf("got %v, want ErrBusy", e)
	}
	other, e := Reserve(home, "codex-audit", 1)
	if e != nil {
		t.Fatal(e)
	}
	other.Close()
	first.Close()
	if SlotsBusy(home) {
		t.Fatal("released slots still reported busy")
	}
	again, e := Reserve(home, "codex-primary", 1)
	if e != nil {
		t.Fatal(e)
	}
	again.Close()
}
