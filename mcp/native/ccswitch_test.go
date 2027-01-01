package main

import "testing"

// --only keeps the named cc-switch providers in the user's order and rejects
// a name that is not there.
func TestSelectCCSwitchRowsKeepsUserOrder(t *testing.T) {
	rows := []ccSwitchRow{{ID: "a", Name: "omni-本机"}, {ID: "b", Name: "OpenAI Official"}, {ID: "c", Name: "codexworker"}}
	got, err := selectCCSwitchRows(rows, []string{"codexworker", " omni-本机"})
	if err != nil || len(got) != 2 || got[0].ID != "c" || got[1].ID != "a" {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, err := selectCCSwitchRows(rows, []string{"missing"}); err == nil {
		t.Fatal("unknown name accepted")
	}
}
