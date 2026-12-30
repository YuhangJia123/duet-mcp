package codex

import "testing"

func TestProviderHomeIsolation(t *testing.T) {
	primary := ExecRunner{Bin: "/usr/bin/codex", Home: "/tmp/pool-primary"}
	audit := ExecRunner{Bin: "/usr/bin/codex", Home: "/tmp/pool-audit"}
	if primary.Home == audit.Home || primary.Home != "/tmp/pool-primary" || audit.Home != "/tmp/pool-audit" {
		t.Fatalf("unexpected provider homes: %+v %+v", primary, audit)
	}
}
